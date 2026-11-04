// import_zip.go 压缩包来源：解压到临时目录，之后按普通文件处理。
//
// 为什么不边解压边喂给解析器：包内文件要先按内容嗅探才知道该按 JSON 还是文本读，
// 而嗅探要读到开头若干字节；解压到磁盘一次铺开、逐个按需打开，逻辑最简单，
// 临时空间也比内存便宜。临时目录在 Close 时整体删除。
//
// 只支持 .zip / .tar.gz（标准库 archive/zip + compress/gzip + archive/tar）。
// 7z / rar 需要第三方解压库，与「自研优先、不轻易引 SDK」的约定不符，不做。
package es

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// 解压上限，用来挡 zip bomb 与误选的大包。
const (
	archiveMaxEntryBytes = 2 << 30 // 单个条目 2GB
	archiveMaxTotalBytes = 8 << 30 // 解压总量 8GB
	archiveMaxEntries    = 5000    // 条目数
)

// archiveKind 读文件头判断真实容器格式（"zip" / "gzip" / "tar" / ""）。
//
// **不能信扩展名**：`tar cvf a.tar.gz` 生成的是未压缩 tar（gzip 那步没执行），
// 按后缀走 gzip.NewReader 就是用户看到的那条 "gzip: invalid header"。
// tar 的 magic 在 offset 257（"ustar"），所以要读满 512 字节。
func archiveKind(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	buf := make([]byte, 512)
	n, _ := io.ReadFull(f, buf) // 小文件会返回 ErrUnexpectedEOF，但 n 有效
	if n >= 4 && buf[0] == 'P' && buf[1] == 'K' {
		return "zip"
	}
	if n >= 2 && buf[0] == 0x1f && buf[1] == 0x8b {
		return "gzip"
	}
	// POSIX 是 "ustar\0"，GNU 是 "ustar  \0"；取前 5 字节两者都覆盖
	if n >= 262 && string(buf[257:262]) == "ustar" {
		return "tar"
	}
	return ""
}

// openSource 打开一个本地文件作为导入来源：压缩包先解压（filter 过滤包内条目），
// 其余按内容分派（filter 对普通文件无意义，忽略）。
func openSource(path, filter string) (recordSource, error) {
	// 先看真实内容：tar 包被命名成 .tar.gz、或直接叫 .tar 的情况都能认出来
	switch archiveKind(path) {
	case "zip", "gzip", "tar":
		return newZipSource(path, filter)
	}
	// 内容认不出来但后缀像压缩包（损坏/空文件）：交给压缩包分支报明确错误，
	// 而不是当文本读进去产生一堆乱码
	lower := strings.ToLower(path)
	for _, ext := range []string{".zip", ".tar.gz", ".tgz", ".tar"} {
		if strings.HasSuffix(lower, ext) {
			return newZipSource(path, filter)
		}
	}
	return newFileSource(path, "")
}

// zipEntryMatch 判断压缩包条目是否命中包内过滤规则。
//
// 规则针对条目路径的文件名部分：含 * / ? 时按通配符整名匹配（大小写不敏感），
// 否则按子串包含匹配；空规则 = 全部命中。规则里带 / 时改按完整条目路径匹配
// （可筛目录，如 2026-10-13/*.log）。日志包常把 access / error 同目录混放
// （用户口径：只要 *_access_*.log 这类格式准确的日志），按文件名过滤最直观。
func zipEntryMatch(name, filter string) bool {
	f := strings.ToLower(strings.TrimSpace(filter))
	if f == "" {
		return true
	}
	target := strings.ToLower(path.Base(name))
	if strings.ContainsRune(f, '/') {
		target = strings.ToLower(path.Clean(name))
	}
	if strings.ContainsAny(f, "*?") {
		ok, err := path.Match(f, target)
		return err == nil && ok
	}
	return strings.Contains(target, f)
}

// zipStats 压缩包条目统计（检查旁白用）。
type zipStats struct {
	total  int // 条目总数（不含目录）
	marked int // 被过滤规则排除的条目数
	kept   int // 实际保留（可导入）的条目数
}

// zipEntry 一个解压出来的文件。
type zipEntry struct {
	path string // 本地临时路径
	name string // 包内相对路径（展示与排错用）
}

// explainArchiveErr 把底层的 IO 截断错误翻译成用户能照着排查的话。
//
// `unexpected EOF` 出现在解压中途，几乎都不是代码问题：压缩没跑完、文件传到一半、
// 或打包时源文件正在被截断（tar 的 "file changed as we read it"）。原文直接抛给用户
// 只会得到「为什么修了还报错」，所以这里给出验证是哪个环节坏的。
func explainArchiveErr(err error) error {
	if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
		return fmt.Errorf("压缩包不完整（%v）：通常是压缩还没结束、文件传输中断，或打包时源文件正在被写。"+
			"请在源机先校验：gzip -t 文件名（无输出=完好），再 tar tzf 文件名 | tail -1 看能否列到最后一个文件", err)
	}
	return err
}

// zipSource 把压缩包内多个文件的记录串成一条流。
type zipSource struct {
	tmpDir string
	filter string // 包内条目过滤规则（空 = 全部）：见 zipEntryMatch
	files  []zipEntry
	total  int      // 条目总数（不含目录）
	marked int      // 被过滤规则排除的条目数
	sample []string // 前几个条目名（无匹配时报错给用户对照）
	idx    int
	cur    recordSource
	closed bool
}

// newZipSource 解压并准备读取；filter 非空时只保留命中规则的条目（不命中的不解压）。
// 包内没有可用文本文件时直接报错（而不是静默导 0 条）。
func newZipSource(p, filter string) (*zipSource, error) {
	filter = strings.TrimSpace(filter)
	if strings.ContainsAny(filter, "*?") {
		if _, err := path.Match(filter, "probe"); err != nil {
			return nil, fmt.Errorf("包内过滤规则不是合法通配符: %v", err)
		}
	}
	tmpDir, err := os.MkdirTemp("", "es-import-")
	if err != nil {
		return nil, fmt.Errorf("创建临时目录失败: %w", err)
	}
	s := &zipSource{tmpDir: tmpDir, filter: filter}
	// 按**内容**分派，不看后缀：扩展名经常骗人（见 extractTar 注释）
	switch archiveKind(p) {
	case "zip":
		err = s.extractZip(p)
	case "gzip":
		err = s.extractTarGz(p)
	case "tar":
		err = s.extractTar(p)
	default:
		err = fmt.Errorf("无法识别的压缩格式：既不是 zip、gzip(.tar.gz/.tgz)，也不是未压缩的 tar")
	}
	if err != nil {
		s.Close()
		return nil, explainArchiveErr(err)
	}
	if len(s.files) == 0 {
		s.Close()
		if filter != "" {
			hint := ""
			if len(s.sample) > 0 {
				hint = "，包内条目如 " + strings.Join(s.sample, "、")
			}
			return nil, fmt.Errorf("压缩包内没有匹配「%s」的文件（共 %d 个条目%s），请检查包内过滤规则",
				filter, s.total, hint)
		}
		return nil, fmt.Errorf("压缩包里没有可导入的文本文件（二进制与不支持的类型已跳过）")
	}
	return s, nil
}

// observe 记录条目总数与前几个条目名（过滤统计与无匹配报错用）。
func (s *zipSource) observe(name string) {
	s.total++
	if len(s.sample) < 3 {
		s.sample = append(s.sample, name)
	}
}

func (s *zipSource) extractZip(path string) error {
	zr, err := zip.OpenReader(path)
	if err != nil {
		return fmt.Errorf("打开 zip 失败: %w", err)
	}
	defer zr.Close()

	var total int64
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		s.observe(f.Name)
		if !zipEntryMatch(f.Name, s.filter) {
			s.marked++
			continue // 不命中过滤规则：连解压都不做
		}
		if f.UncompressedSize64 > archiveMaxEntryBytes {
			continue // 单条目过大：跳过它，不牵连其余文件
		}
		if total += int64(f.UncompressedSize64); total > archiveMaxTotalBytes {
			return fmt.Errorf("解压总量超过 %d GB，请先自行筛选后再导入", archiveMaxTotalBytes>>30)
		}
		if len(s.files) >= archiveMaxEntries {
			return fmt.Errorf("压缩包内文件超过 %d 个，请先自行筛选后再导入", archiveMaxEntries)
		}
		rc, err := f.Open()
		if err != nil {
			continue
		}
		err = s.saveEntry(rc, f.Name)
		rc.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *zipSource) extractTarGz(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("打开 gzip 失败: %w", err)
	}
	defer gz.Close()
	return s.walkTar(tar.NewReader(gz))
}

// extractTar 读**未压缩**的 tar。
//
// 必须单独一条路：`tar cvf a.tar.gz` 这种写法生成的是纯 tar（gzip 那步根本没执行），
// 或者先 tar 再改名。按扩展名直接 gzip.NewReader 必然报 "gzip: invalid header"。
// pigz 产出的仍是标准 gzip 流，走 extractTarGz 即可，不需要额外支持。
func (s *zipSource) extractTar(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return s.walkTar(tar.NewReader(f))
}

// walkTar tar 条目遍历（gzip 与纯 tar 共用同一套解压/过滤/限额逻辑）。
func (s *zipSource) walkTar(tr *tar.Reader) error {
	var total int64
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("读取 tar 失败: %w", err)
		}
		// 只要普通文件：符号链接、设备文件、目录都跳过
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeRegA {
			continue
		}
		s.observe(hdr.Name)
		if !zipEntryMatch(hdr.Name, s.filter) {
			s.marked++
			continue // 不命中过滤规则：连解压都不做
		}
		if hdr.Size > archiveMaxEntryBytes {
			continue
		}
		if total += hdr.Size; total > archiveMaxTotalBytes {
			return fmt.Errorf("解压总量超过 %d GB，请先自行筛选后再导入", archiveMaxTotalBytes>>30)
		}
		if len(s.files) >= archiveMaxEntries {
			return fmt.Errorf("压缩包内文件超过 %d 个，请先自行筛选后再导入", archiveMaxEntries)
		}
		if err := s.saveEntry(tr, hdr.Name); err != nil {
			return err
		}
	}
}

// saveEntry 把单个条目落盘；二进制文件与路径越界的条目直接忽略。
func (s *zipSource) saveEntry(rc io.Reader, name string) error {
	dst, ok := safeJoin(s.tmpDir, name)
	if !ok {
		return nil // zip slip：条目名带 ../ 想写到临时目录之外，丢掉
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	br := bufio.NewReaderSize(rc, 64<<10)
	head, _ := br.Peek(sniffBytes)
	if looksBinary(head) {
		return nil // 图片 / 可执行文件：当文本读只会写进去一堆乱码
	}
	f, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := io.Copy(f, br); err != nil {
		return err
	}
	s.files = append(s.files, zipEntry{path: dst, name: filepath.ToSlash(name)})
	return nil
}

func (s *zipSource) Next() (*record, error) {
	for {
		if s.cur == nil {
			if s.idx >= len(s.files) {
				return nil, io.EOF
			}
			e := s.files[s.idx]
			s.idx++
			src, err := newFileSource(e.path, e.name)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", e.name, err)
			}
			s.cur = src
		}
		rec, err := s.cur.Next()
		if err == io.EOF {
			s.cur.Close()
			s.cur = nil
			continue // 这个文件读完了，换下一个
		}
		if err != nil {
			return nil, err
		}
		return rec, nil
	}
}

func (s *zipSource) Close() error {
	if s.closed {
		return nil
	}
	s.closed = true
	if s.cur != nil {
		s.cur.Close()
		s.cur = nil
	}
	return os.RemoveAll(s.tmpDir)
}

// FileCursor 实现 fileStepper：正在读第几个条目（1-based）与条目总数。
func (s *zipSource) FileCursor() (int, int) { return s.idx, len(s.files) }

// safeJoin 把包内条目名拼到根目录下，并确认结果没跑出根目录。
//
// 归一化必须按 POSIX 语义（path 而非 filepath）：压缩包条目名恒用 '/' 分隔，
// 而在 Windows 上 filepath 会把 "/abs/evil" 当成相对路径（没有盘符就不算绝对），
// 于是 zip slip 检查会被绕过。
func safeJoin(root, name string) (string, bool) {
	clean := path.Clean(name)
	if clean == "." || clean == ".." || path.IsAbs(clean) || strings.HasPrefix(clean, "../") {
		return "", false
	}
	local := filepath.FromSlash(clean)
	// Windows 专有风险：条目名带盘符（C:\x）或 "C:evil"（ADS 写法）都会跑出临时目录
	if filepath.IsAbs(local) || filepath.VolumeName(local) != "" {
		return "", false
	}
	dst := filepath.Join(root, local)
	rel, err := filepath.Rel(root, dst)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return dst, true
}

// looksBinary 判断是否二进制内容：前 512 字节里出现 NUL 基本可以断定。
func looksBinary(head []byte) bool {
	return bytes.IndexByte(head, 0) >= 0
}

// 合并视图的公共逻辑：把多个真实命名空间里的配置按 (group, dataId) 合并、比对一致性。
//
// 背景：蓝绿发布要求服务发现按命名空间隔离，配置却要在两（多）个命名空间里保持一致；
// Nacos 不支持跨命名空间引用配置，只能物理存两份。工具侧的「合并命名空间」把这几份
// 当成一个虚拟命名空间来用：改一次写所有成员，隐藏 / 排序只动工具自己的记录，不碰 Nacos。
package nacos

import (
	"context"
	"sort"
	"strings"
	"sync"

	"infra-ops/model"
)

const (
	mergeMaxNamespaces = 8
	mergeMaxPages      = 15 // 单侧最多翻 15 页 × 200 条，防止误配把实例打爆
	mergePageSize      = 200
	// mergeFixConcurrency 补 md5 时的并发上限：单实例 8 个并发足够，别把 Nacos 打疼
	mergeFixConcurrency = 6
)

// mergedSource 某条配置在单个命名空间里的状态。
type mergedSource struct {
	Namespace string `json:"namespace"`
	Exists    bool   `json:"exists"`
	MD5       string `json:"md5"`
	Type      string `json:"type"`
	Error     string `json:"error,omitempty"`
	Content   string `json:"content,omitempty"`
}

// mergedItem 合并后的列表项：state 是给界面打标的唯一依据。
type mergedItem struct {
	DataID  string         `json:"data_id"`
	Group   string         `json:"group"`
	Type    string         `json:"type"`
	AppName string         `json:"app_name"`
	MD5     string         `json:"md5"`
	State   string         `json:"state"` // same / diff / partial
	Sort    int            `json:"sort"`  // 合并命名空间里的显示顺序（列表模式由收录清单给出）
	Sources []mergedSource `json:"sources"`
}

// parseMergedNamespaces 解析命名空间列表：拆分逗号、去重、限个数。
// public 的 ID 是空串，不能当"空值"丢掉——所以这里只做去重，有效性交给调用方按数量判断。
func parseMergedNamespaces(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, raw := range in {
		for _, ns := range strings.Split(raw, ",") {
			ns = strings.TrimSpace(ns)
			if seen[ns] {
				continue
			}
			seen[ns] = true
			out = append(out, ns)
		}
	}
	if len(out) > mergeMaxNamespaces {
		out = out[:mergeMaxNamespaces]
	}
	return out
}

// nsLabel 报错时给命名空间一个可读名字：public 的 ID 是空串，直接拼进消息会变成「」
func nsLabel(ns string) string {
	if ns == "" {
		return "public"
	}
	return ns
}

// listAllConfigs 取某命名空间下的全部配置（合并需要全集才能算差异）。
func listAllConfigs(ctx context.Context, cl *client, ns, dataID, group string) ([]model.NacosConfigItem, error) {
	out := make([]model.NacosConfigItem, 0, mergePageSize)
	for page := 1; page <= mergeMaxPages; page++ {
		items, total, err := fetchConfigPage(ctx, cl, ns, page, mergePageSize, dataID, group)
		if err != nil {
			return nil, err
		}
		out = append(out, items...)
		if len(items) < mergePageSize || int64(len(out)) >= total {
			break
		}
	}
	return out, nil
}

func mergeKey(group, dataID string) string { return group + "\x00" + dataID }

// mergeConfigItems 把各命名空间的列表按 (group, dataId) 合并成并集。
func mergeConfigItems(nss []string, per map[string][]model.NacosConfigItem) []mergedItem {
	index := make(map[string]*mergedItem)
	order := make([]string, 0, len(per[nss[0]]))
	for _, ns := range nss {
		for _, it := range per[ns] {
			key := mergeKey(it.Group, it.DataID)
			row, ok := index[key]
			if !ok {
				row = &mergedItem{
					DataID: it.DataID, Group: it.Group, Type: it.Type, AppName: it.AppName,
					Sources: make([]mergedSource, len(nss)),
				}
				// 先把所有命名空间的槽位占好，缺的那一侧也要出现在 sources 里
				for i, n := range nss {
					row.Sources[i] = mergedSource{Namespace: n}
				}
				index[key] = row
				order = append(order, key)
			}
			for i, n := range nss {
				if n != ns {
					continue
				}
				row.Sources[i] = mergedSource{Namespace: n, Exists: true, MD5: it.MD5, Type: it.Type}
			}
			// 主侧元信息优先：后面出现的只在主侧缺失时补位
			if row.MD5 == "" && it.MD5 != "" {
				row.MD5 = it.MD5
				row.Type = it.Type
				row.AppName = it.AppName
			}
			if row.Type == "" && it.Type != "" {
				row.Type = it.Type
			}
		}
	}
	out := make([]mergedItem, 0, len(order))
	for _, key := range order {
		row := index[key]
		row.State = mergeState(row.Sources)
		out = append(out, *row)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].DataID != out[j].DataID {
			return out[i].DataID < out[j].DataID
		}
		return out[i].Group < out[j].Group
	})
	return out
}

// fillMissingMD5 给仍然没有 md5 的槽位按需读详情补齐。
//
// 正常路径走不到这里：检索响应里带正文，fetchConfigPage 已经算好 md5。只有
// 「既不回 md5 也不回正文」的 Nacos 版本才会触发。宁可多几次请求，也不能把
// 读不到当成一致——那等于把不一致的配置直接放进合并空间。
func fillMissingMD5(ctx context.Context, cl *client, nss []string, per map[string][]model.NacosConfigItem) {
	type job struct {
		ns  string
		idx int
	}
	jobs := make([]job, 0, len(per))
	for _, ns := range nss {
		for i := range per[ns] {
			if per[ns][i].MD5 == "" {
				jobs = append(jobs, job{ns: ns, idx: i})
			}
		}
	}
	if len(jobs) == 0 {
		return
	}
	sem := make(chan struct{}, mergeFixConcurrency)
	var wg sync.WaitGroup
	for _, j := range jobs {
		wg.Add(1)
		go func(j job) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-sem }()
			d, err := fetchConfigDetail(ctx, cl, j.ns, per[j.ns][j.idx].DataID, per[j.ns][j.idx].Group)
			if err != nil {
				return
			}
			md5 := d.MD5
			if md5 == "" {
				md5 = md5Hex(d.Content)
			}
			per[j.ns][j.idx].MD5 = md5
		}(j)
	}
	wg.Wait()
}

// mergeState 判定一条配置在多个命名空间里的一致程度。
//
// ★ 空 md5 是「不知道」，不是「一样」：Nacos 某些版本的列表接口不回 md5，
// 若把空串当相等，所有条目都会被标成 same，引进来才发现两侧内容其实不同。
// 因此这里只有每一侧都拿到 md5 且全部相同才返回 same，读不到的一律 unknown。
func mergeState(sources []mergedSource) string {
	exists, known := 0, 0
	first := ""
	diff, unknown := false, false
	for _, s := range sources {
		if !s.Exists {
			continue
		}
		exists++
		if s.MD5 == "" {
			unknown = true
			continue
		}
		known++
		if known == 1 {
			first = s.MD5
			continue
		}
		if s.MD5 != first {
			diff = true
		}
	}
	switch {
	case exists == 0:
		return "missing"
	case exists < len(sources):
		return "partial"
	case diff:
		return "diff"
	case unknown:
		return "unknown"
	default:
		return "same"
	}
}

func firstErr(sides []mergedSource) string {
	for _, s := range sides {
		if s.Error != "" {
			return s.Error
		}
	}
	return "配置不存在"
}

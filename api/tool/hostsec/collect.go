// collect.go 主机侧只读采集脚本与分段解析。
//
// 口径（用户拍板）：AI 永不接触主机；SSH 只执行**平台内置**的固定命令拉内容回本地。
// 本脚本是硬编码的一段 shell —— 前端只能选择跑或不跑，没有任何入口能把命令传进来，
// 所以注入面为零；每段输出都有行数上限，几 GB 的日志也拖不垮采集。
//
// 段落用 ===NAME=== 分隔（照 linuxpatch 的 scanScript 模式）：
//   - LC_ALL=C 强制英文输出（判定关键词全按英文匹配，中文 locale 会认不出）；
//   - 全程只读：last/journalctl/ss/ps/find/cat/systemctl is-active… 不写任何文件、
//     不启停任何服务（「审计服务没开」只检测并提醒，开启由人决定）；
//   - 敏感边界：/etc/shadow 只回传「空密码账户名」统计，绝不回传哈希；
//     authorized_keys 只回传 key 类型与末尾注释摘要，不回传完整公钥。
package hostsec

import "strings"

// collectScript 只读采集脚本。段落清单：
//
//	OS       发行版（ID|VERSION_ID|PLATFORM_ID|PRETTY_NAME —— 版本决定 dnf/yum、authselect/authconfig、EOL 判定）
//	COLLECT  采集身份与时间（user/uid/time）—— 非 root 时关键段不可读，必须让规则层与 AI 都知道
//	AUDITD   auditd 运行/自启/安装状态 —— 登录与系统调用审计的总开关
//	CMDAUDIT auditd 规则清单（auditctl -l）：判定是否审计命令执行（execve）
//	HISTSHR  历史共享配置（/etc/bashrc、~/.bashrc… 里的 histappend / PROMPT_COMMAND /
//	         SHARE_HISTORY）：判定并发 SSH 会话的命令历史是否共享（不共享则历史不完整）
//	SYSLOG   rsyslog / syslog-ng 是否在跑 + journald 是否持久化
//	MESSAGES 系统日志内容（/var/log/messages 优先，journalctl 兜底；OOM / segfault / pam 失败判定数据源）
//	AUTHLOG  SSH 认证日志（secure / auth.log 优先，都读不到再 journalctl 兜底）
//	WTMP     成功登录采样（last -F）
//	BTMP     失败登录采样（lastb -F，爆破判定主数据源）
//	WHO      当前在线会话（who）
//	ACCOUNTS /etc/passwd 账户行（user|uid|shell|home），另有 nohome:/mtime:/amtime: 补充行
//	PRIV     提权路径（wheel/sudo/admin 组成员 + sudoers 非注释行）
//	FSPRIV   文件提权面（SUID/SGID 清单、getcap 结果、/etc 下 world-writable / 无属主文件）
//	SHADOW   空密码账户名（只报名字）
//	KEYS     authorized_keys 清单（key 类型 + 注释摘要 + kmtime 修改时间）+ SSH 主机密钥 mtime
//	HISTORY  各用户 shell 历史（.bash_history / .zsh_history，命令审计数据源）
//	CRON     root 与系统级定时任务内容
//	CRONSCRIPTS 定时任务引用脚本的内容采样（run-parts 目录列清单；脚本头部限长回传）
//	ATJOB    at 一次性任务（atq + at -c 正文尾部采样；空队列显式 none）
//	TRUST    内网信任与登录注入面（/etc/hosts、hosts.equiv、.rhosts、environment、
//	         ld.so.conf.d、profile.d 清单与头部）
//	KERNEL   内核与落盘执行面（uname/tainted/core_pattern/binfmt/mounts/lsmod）
//	PKG      软件包安装时间线（rpm -qa --last，给文件变更找归因）
//	RECENT   近 7 天变更的系统文件（/usr/bin /usr/sbin /etc，带时间戳；空集合显式 none）
//	UNITS    已启用服务清单 / 计时器
//	AUTOSTART 自启动与守护进程（running 服务 / 非包管理 enabled unit 原文与 drop-in /
//	         用户级 unit 清单 / supervisord 配置 / 全部 unit drop-in 文件 / SysV chkconfig /
//	         内核模块加载面）—— 前端「自启项」页签的解析素材
//	RC       rc.local 与 ld.so.preload（持久化后门常用落点）
//	SSH      SSH 生效配置（sshd -T 精选）+ sshd_config.d drop-in 原文（Rocky 9/10 用 drop-in）
//	NET      监听端口（ss -tunlp：含启动进程与属主，供「端口是谁启动的」关联）
//	NETCONN  出站/连接面（established 采样、ss -s、conntrack、ip addr/route/neigh）
//	K8S      k8s 节点角色与集群归属：unit/bin/静态 Pod 清单/kubeconfig 的 server、name/CA 哈希/
//	          运行时/CNI。只读 kubeconfig 的 server、name 行，绝不回传 client-key-data 等凭据。
//	CONTAINER 容器清单与特权/挂载面（docker|podman）
//	FIREWALL 防火墙状态与放通（firewalld 优先，nft/iptables 兜底）
//	SELINUX  SELinux 运行模式与 /etc/selinux/config（RHEL 系默认 enforcing，关掉是重大降级）
//	FAILED   失败的服务（systemctl --failed）：崩溃循环/启动即挂的直接信号
//	PAM      登录防护（pam_faillock / pam_pwquality 关键行 + pwquality.conf）
//	HARDEN   内核/加密加固抽查（sysctl 关键项 + crypto-policies + 时间同步）
//	INTEGRITY 包完整性抽查（rpm -Va 限时 45s，只报大小/权限/属主变化；digest 关闭控耗时；
//	         带 uid/flag/rc 探测行 —— 区分“确实无变化”与“非 root / rpm 不支持参数 / 超时”）
//	PROC     CPU 占用前列进程 + 非常规路径/已删除的运行中可执行文件（/proc/*/exe）
//	TMP      /tmp /var/tmp /dev/shm 下的可执行文件
const collectScript = `export LC_ALL=C
echo '===OS==='
# 四段：ID|VERSION_ID|PLATFORM_ID|PRETTY_NAME。VERSION_ID 是给规则层分版本的（EL7/8/9/10），
# 旧版采集端只有 ID|PRETTY_NAME，解析层两种都兼容。
if [ -r /etc/os-release ]; then . /etc/os-release 2>/dev/null; echo "${ID:-unknown}|${VERSION_ID:-}|${PLATFORM_ID:-}|${PRETTY_NAME:-}"; else echo 'unknown|||'; fi
echo '===COLLECT==='
echo "user: $(id -un)"
echo "uid: $(id -u)"
echo "time: $(date -Is 2>/dev/null || date)"
echo '===AUDITD==='
systemctl is-active auditd 2>/dev/null || echo inactive
systemctl is-enabled auditd 2>/dev/null || echo disabled
command -v auditctl >/dev/null 2>&1 && echo installed || echo missing
echo '===CMDAUDIT==='
command -v auditctl >/dev/null 2>&1 && auditctl -l 2>/dev/null | head -n 40 || echo 'auditctl: unavailable'
echo '===HISTSHR==='
for f in /etc/bashrc /etc/profile /etc/zshrc; do
  if [ -r "$f" ] && [ -f "$f" ]; then
    echo "file: $f"
    grep -n -e histappend -e PROMPT_COMMAND -e 'history -a' -e 'history -r' -e SHARE_HISTORY -e INC_APPEND_HISTORY -e HISTSIZE -e HISTFILESIZE "$f" 2>/dev/null | head -n 30
  fi
done
for f in /etc/profile.d/*.sh /root/.bashrc /root/.bash_profile /root/.zshrc /home/*/.bashrc /home/*/.bash_profile /home/*/.zshrc; do
  if [ -r "$f" ] && [ -f "$f" ]; then
    echo "file: $f"
    grep -n -e histappend -e PROMPT_COMMAND -e 'history -a' -e 'history -r' -e SHARE_HISTORY -e INC_APPEND_HISTORY -e HISTSIZE -e HISTFILESIZE "$f" 2>/dev/null | head -n 20
  fi
done
echo '===SYSLOG==='
systemctl is-active rsyslog 2>/dev/null || echo inactive
systemctl is-active syslog-ng 2>/dev/null || echo inactive
if [ -d /var/log/journal ]; then echo 'journal: persistent'; else echo 'journal: volatile'; fi
echo '===MESSAGES==='
if [ -r /var/log/messages ]; then
  echo 'source: /var/log/messages'
  tail -n 300 /var/log/messages | head -c 120000
elif command -v journalctl >/dev/null 2>&1; then
  echo 'source: journalctl (-7d)'
  journalctl -q --no-pager --since '-7 days' 2>/dev/null | tail -n 300 | head -c 120000
else
  echo 'source: none'
fi
echo '===AUTHLOG==='
hit=0
for f in /var/log/secure /var/log/auth.log; do
  if [ -r "$f" ]; then
    hit=1
    echo "file: $f"
    tail -n 150 "$f" | head -c 120000
  fi
done
if [ "$hit" = "0" ]; then
  command -v journalctl >/dev/null 2>&1 && journalctl _COMM=sshd --since '-7 days' --no-pager 2>/dev/null | tail -n 200 | head -c 120000
fi
echo '===WTMP==='
last -n 60 -F 2>/dev/null | head -n 60
echo '===BTMP==='
lastb -n 120 -F 2>/dev/null | head -c 120000
echo '===WHO==='
who 2>/dev/null | head -n 20
echo '===ACCOUNTS==='
awk -F: '{print $1"|"$3"|"$7"|"$6}' /etc/passwd 2>/dev/null
while IFS=: read -r u _p _u _g _c home shell; do
  case "$shell" in */bash|*/sh|*/zsh|*/dash|*/ksh) [ -d "$home" ] || echo "nohome:$u:$home";; esac
done < /etc/passwd
stat -c 'mtime:%y' /etc/passwd 2>/dev/null
[ -e /etc/shadow ] && stat -c "amtime:/etc/shadow %a %U:%G %y" /etc/shadow 2>/dev/null
[ -e /etc/group ] && stat -c "amtime:/etc/group %a %U:%G %y" /etc/group 2>/dev/null
[ -e /etc/gshadow ] && stat -c "amtime:/etc/gshadow %a %U:%G %y" /etc/gshadow 2>/dev/null
[ -e /etc/sudoers ] && stat -c "amtime:/etc/sudoers %a %U:%G %y" /etc/sudoers 2>/dev/null
[ -e /etc/sudoers.d ] && stat -c "amtime:/etc/sudoers.d %a %U:%G %y" /etc/sudoers.d 2>/dev/null
echo '===PRIV==='
echo "collect-as: $(id -un) uid=$(id -u)"
for g in wheel sudo admin; do
  if getent group "$g" >/dev/null 2>&1; then
    echo "group: $g -> $(getent group "$g" | cut -d: -f4)"
  fi
done
for f in /etc/sudoers /etc/sudoers.d/*; do
  if [ -r "$f" ] && [ -f "$f" ]; then
    echo "file: $f"
    grep -v -e '^#' -e '^$' "$f" 2>/dev/null | head -n 40
  fi
done
echo '===FSPRIV==='
echo '--- SUID/SGID ---'
# 逐挂载点扫（-xdev 只保证不跨文件系统）：/var、/home 单独分区时，只扫 / 会整段漏掉。
if command -v findmnt >/dev/null 2>&1; then
  timeout 60 sh -c 'for m in $(findmnt -rno TARGET 2>/dev/null); do find "$m" -xdev \( -perm -4000 -o -perm -2000 \) -type f 2>/dev/null; done' | head -n 80
else
  timeout 60 find / -xdev \( -perm -4000 -o -perm -2000 \) -type f 2>/dev/null | head -n 80
fi
echo '--- capabilities ---'
command -v getcap >/dev/null 2>&1 && timeout 40 getcap -r /usr /bin /sbin /etc /opt 2>/dev/null | head -n 30 || echo 'getcap: unavailable'
echo '--- /etc world-writable / 无属主 ---'
find /etc -xdev \( -perm -0002 -o -nouser -o -nogroup \) -type f 2>/dev/null | head -n 30
echo '===SHADOW==='
awk -F: '($2==""){print "emptypw:" $1}' /etc/shadow 2>/dev/null
echo '===KEYS==='
for f in /root/.ssh/authorized_keys /home/*/.ssh/authorized_keys; do
  if [ -r "$f" ]; then
    n=$(grep -c -v -e '^#' -e '^$' "$f" 2>/dev/null)
    echo "file: $f keys: $n"
    echo "kmtime: $f $(stat -c '%a %U:%G %y' "$f" 2>/dev/null)"
    grep -v -e '^#' -e '^$' "$f" 2>/dev/null | awk '{print substr($1,1,16) " … " substr($NF,1,40)}' | head -n 30
  fi
done
# SSH 主机密钥修改时间：被替换 = 中间人信号（key 内容不回传，只要时间线）
echo '--- ssh host keys ---'
for f in /etc/ssh/ssh_host_*_key /etc/ssh/ssh_host_*_key.pub; do
  [ -f "$f" ] && echo "hkey: $f $(stat -c '%a %U:%G %y' "$f" 2>/dev/null)"
done
echo '===HISTORY==='
for f in /root/.bash_history /root/.zsh_history /home/*/.bash_history /home/*/.zsh_history; do
  if [ -r "$f" ] && [ -f "$f" ]; then
    echo "file: $f"
    tail -n 200 "$f" 2>/dev/null | head -c 30000
  fi
done
echo '===CRON==='
crontab -l 2>/dev/null | grep -v -e '^#' -e '^$' | head -n 60
for f in /etc/crontab /etc/cron.d/* /var/spool/cron/* /var/spool/cron/crontabs/*; do
  if [ -r "$f" ]; then
    echo "file: $f"
    grep -v -e '^#' -e '^$' "$f" 2>/dev/null | head -n 30
  fi
done
echo '===CRONSCRIPTS==='
# 定时任务引用的脚本内容采样（用户口径：光有路径判断不了脚本在干嘛）。只读、限量：
# run-parts 目录只列清单（含属主/权限/时间）不读内容；cron 条目里的绝对路径去重后最多取 15 个，
# 排除敏感文件与二进制（grep -Iq 只放文本），每个文件回传头部 3KB。
# 定长截断避免被超大脚本拖垮；脚本头（shebang/注释/前半段命令）足够判断用途。
for d in /etc/cron.hourly /etc/cron.daily /etc/cron.weekly /etc/cron.monthly; do
  [ -d "$d" ] && { echo "--- $d (dir)"; ls -l "$d" 2>/dev/null | tail -n +2 | head -n 20; }
done
{ crontab -l 2>/dev/null; cat /etc/crontab /etc/cron.d/* /var/spool/cron/* /var/spool/cron/crontabs/* 2>/dev/null; } | grep -v -e '^#' -e '^$' | grep -oE '/[A-Za-z0-9._/-]+' | sort -u | head -n 15 | while read -r f; do
  case "$f" in */shadow|*/gshadow|*/.ssh/*|*/authorized_keys|*/id_rsa|*/id_dsa|*/id_ed25519|*.pem) continue ;; esac
  [ -f "$f" ] || continue
  grep -Iq . "$f" 2>/dev/null || continue
  echo "--- $f"
  head -c 3000 "$f" 2>/dev/null
  echo ""
done
echo '===ATJOB==='
# at 一次性任务：与 cron 同级的持久化面（atq 只给任务号/时间，at -c 才看得到正文——
# 取尾部 25 行即命令段，环境变量段略过）。空队列显式输出 none：区分「查过为空」与「没采」。
if command -v atq >/dev/null 2>&1; then
  jobs=$(atq 2>/dev/null | head -n 20)
  if [ -n "$jobs" ]; then
    echo "$jobs"
    echo '--- at -c（前 3 个任务正文尾部）---'
    for j in $(atq 2>/dev/null | awk '{print $1}' | head -n 3); do
      echo "--- job $j"
      at -c "$j" 2>/dev/null | tail -n 25
    done
  else
    echo 'none'
  fi
else
  echo 'atq: unavailable'
fi
echo '===UNITS==='
systemctl list-unit-files --type=service --state=enabled --no-pager 2>/dev/null | head -n 90
echo '===TIMERS==='
systemctl list-timers --no-pager 2>/dev/null | head -n 25
echo '===AUTOSTART==='
# 自启动与守护进程（用户口径：采集越全面越好）：只看「不属于任何 RPM 包」的 enabled unit——
# 手工/自研常驻服务（上传的控制台、后门式守护进程）都在这一类；包管理的 unit 被篡改由 rpm -Va 覆盖，
# 不重复回传。unit 原文含 ExecStart/User/Environment/Restart，凭据值由后端 maskSecrets 掩码。
echo '--- running services ---'
systemctl list-units --type=service --state=running --no-legend 2>/dev/null | head -n 50
echo '--- non-package enabled units ---'
for u in $(systemctl list-unit-files --type=service --state=enabled --no-legend 2>/dev/null | awk '{print $1}' | head -n 40); do
  p=""
  for d in /etc/systemd/system /usr/lib/systemd/system /run/systemd/system; do
    [ -f "$d/$u" ] && { p="$d/$u"; break; }
  done
  [ -n "$p" ] || continue
  rpm -qf "$p" >/dev/null 2>&1 && continue
  echo "unit: $u ($p)"
  head -n 30 "$p" 2>/dev/null
  for dd in /etc/systemd/system/$u.d /run/systemd/system/$u.d; do
    [ -d "$dd" ] && { echo "--- drop-in $dd"; grep -v -e '^#' -e '^$' "$dd"/*.conf 2>/dev/null | head -n 15; }
  done
done
echo '--- user units ---'
ls -ld /root/.config/systemd/user /home/*/.config/systemd/user 2>/dev/null | head -n 10
ls -l /root/.config/systemd/user /home/*/.config/systemd/user 2>/dev/null | head -n 20
echo '--- supervisor ---'
for f in /etc/supervisord.conf /etc/supervisord.d/*.conf /etc/supervisord.d/*.ini; do
  if [ -r "$f" ] && [ -f "$f" ]; then echo "--- $f"; grep -v -e '^#' -e '^$' "$f" 2>/dev/null | head -n 25; fi
done
# 下面三类是「重启后照样起来」的补充面，规则层不逐条判，统一进自启清单（前端「自启项」页签）：
#   drop-in  给**包管理 unit** 追加配置（attacker 最爱：不动 unit 文件，rpm -Va 查不出新增文件）；
#   sysv     EL7 遗留的 init.d/chkconfig 启动项；
#   modules  /etc/modules-load.d 与 modprobe install 指令（开机加载内核模块，rootkit 常见落点）。
echo '--- all drop-ins ---'
find /etc/systemd/system -maxdepth 3 -path '*.d/*.conf' 2>/dev/null | head -n 30
echo '--- sysv init.d ---'
ls /etc/rc.d/init.d 2>/dev/null | head -n 30
command -v chkconfig >/dev/null 2>&1 && chkconfig --list 2>/dev/null | grep -E ':on' | head -n 20
echo '--- modules-load / modprobe ---'
for f in /etc/modules-load.d/*.conf; do
  [ -f "$f" ] && { echo "--- $f"; grep -v -e '^#' -e '^$' "$f" 2>/dev/null | head -n 10; }
done
grep -h -E '^[[:space:]]*install' /etc/modprobe.d/*.conf 2>/dev/null | head -n 10
echo '===RC==='
if [ -r /etc/rc.local ]; then echo 'file: /etc/rc.local'; grep -v -e '^#' -e '^$' /etc/rc.local 2>/dev/null | head -n 20; fi
if [ -r /etc/ld.so.preload ]; then echo 'file: /etc/ld.so.preload'; head -n 10 /etc/ld.so.preload; fi
echo '===TRUST==='
# 内网信任与登录注入面（用户口径）：/etc/hosts 与 hosts.equiv/.rhosts 是横向移动与免密信任落点；
# /etc/environment、ld.so.conf.d、profile.d 是环境注入与动态库劫持面——全部只读限长。
echo '--- /etc/hosts ---'
grep -v -e '^#' -e '^$' /etc/hosts 2>/dev/null | head -n 30
if [ -r /etc/hosts.equiv ]; then echo '--- /etc/hosts.equiv ---'; head -n 20 /etc/hosts.equiv; fi
for f in /root/.rhosts /home/*/.rhosts; do
  if [ -r "$f" ] && [ -f "$f" ]; then echo "--- $f"; head -n 20 "$f"; fi
done
if [ -r /etc/environment ]; then echo '--- /etc/environment ---'; head -n 20 /etc/environment; fi
echo '--- /etc/ld.so.conf.d ---'
n=0
for f in /etc/ld.so.conf.d/*.conf; do
  [ -f "$f" ] || continue
  n=$((n+1)); [ "$n" -gt 15 ] && break
  echo "--- $f"
  grep -v -e '^#' -e '^$' "$f" 2>/dev/null | head -n 10
done
echo '--- /etc/profile.d ---'
n=0
for f in /etc/profile.d/*.sh; do
  [ -f "$f" ] || continue
  n=$((n+1)); [ "$n" -gt 20 ] && break
  echo "--- $f $(stat -c '%a %U:%G %y' "$f" 2>/dev/null)"
  head -n 8 "$f" 2>/dev/null
done
echo '===SSH==='
sshd -T 2>/dev/null | grep -iE '^(permitrootlogin|passwordauthentication|permitemptypasswords|maxauthtries|maxsessions|x11forwarding|allowusers|allowgroups|denyusers|port|pubkeyauthentication|kbdinteractiveauthentication|usepam|logingracetime) ' | head -n 30
for f in /etc/ssh/sshd_config /etc/ssh/sshd_config.d/*.conf; do
  if [ -r "$f" ] && [ -f "$f" ]; then
    echo "file: $f"
    grep -v -e '^#' -e '^$' "$f" 2>/dev/null | head -n 30
  fi
done
echo '===NET==='
ss -tunlp 2>/dev/null | head -n 80
echo '===PORTMAP==='
# 端口归属的第二条证据链。
# ss -p 拿不到进程名有两种常见原因：进程在**别的 netns**（容器里）、或当前用户权限不足。
# 这里不用 ss -e 的 ino 字段 —— 实测它与 /proc/<pid>/fd 的 socket 编号对不上（两次跑出不同值）；
# /proc/net/tcp{,6} 的 inode 才是真正与 fd 一致的那个（已用 ss/socket:[N] 三方对齐验证过）。
# 拿到 inode 后遍历 /proc/<pid>/fd 反查 pid，再配合 PROC 段的 comm/exe 得到进程名。
# 端口清单带协议：tcp 的监听态是 0A(LISTEN)，udp 的 bound socket 一律是 07，
# 两者都要（DNS/NTP 这类服务只开 UDP，只采 TCP 会漏掉）。
echo '--- listen tcp ---'
awk 'function h2d(h,  i,n,c){n=0;h=tolower(h);for(i=1;i<=length(h);i++){c=index("0123456789abcdef",substr(h,i,1))-1;n=n*16+c}return n}
  NR>1 && $4=="0A" {split($2,a,":"); printf "proto=tcp port=%d inode=%s uid=%s\n", h2d(a[2]), $10, $8}' /proc/net/tcp 2>/dev/null | head -n 60
echo '--- listen tcp6 ---'
awk 'function h2d(h,  i,n,c){n=0;h=tolower(h);for(i=1;i<=length(h);i++){c=index("0123456789abcdef",substr(h,i,1))-1;n=n*16+c}return n}
  NR>1 && $4=="0A" {split($2,a,":"); printf "proto=tcp port=%d inode=%s uid=%s\n", h2d(a[2]), $10, $8}' /proc/net/tcp6 2>/dev/null | head -n 60
echo '--- listen udp ---'
awk 'function h2d(h,  i,n,c){n=0;h=tolower(h);for(i=1;i<=length(h);i++){c=index("0123456789abcdef",substr(h,i,1))-1;n=n*16+c}return n}
  NR>1 && $4=="07" {split($2,a,":"); printf "proto=udp port=%d inode=%s uid=%s\n", h2d(a[2]), $10, $8}' /proc/net/udp 2>/dev/null | head -n 60
echo '--- listen udp6 ---'
awk 'function h2d(h,  i,n,c){n=0;h=tolower(h);for(i=1;i<=length(h);i++){c=index("0123456789abcdef",substr(h,i,1))-1;n=n*16+c}return n}
  NR>1 && $4=="07" {split($2,a,":"); printf "proto=udp port=%d inode=%s uid=%s\n", h2d(a[2]), $10, $8}' /proc/net/udp6 2>/dev/null | head -n 60
LISTEN_INO=$(awk 'NR>1 && ($4=="0A" || $4=="07") {print $10}' /proc/net/tcp /proc/net/tcp6 /proc/net/udp /proc/net/udp6 2>/dev/null | sort -u | tr '\n' ' ')
echo "--- listen inodes: ${LISTEN_INO:-none} ---"
if [ -n "$LISTEN_INO" ]; then
  echo '--- inode -> pid ---'
  for p in /proc/[0-9]*; do
    pid="${p#/proc/}"
    for fd in "$p"/fd/*; do
      l=$(readlink "$fd" 2>/dev/null) || continue
      case "$l" in
        socket:\[*)
          ino=$(echo "$l" | tr -cd '0-9')
          case " $LISTEN_INO " in *" $ino "*) echo "$ino $pid" ;; esac
          ;;
      esac
    done
  done 2>/dev/null | head -n 80
fi
echo '===NETCONN==='
# 出站面（用户口径：反弹 shell / 挖矿 / C2 全在出站）：已建立连接采样 + 汇总 + 连接跟踪表水位 +
# 接口/路由/邻居表（异常 tun/额外地址/策略路由/ARP 异常都在这里露头）。全部只读限长。
echo '--- established ---'
ss -tnp state established 2>/dev/null | head -n 40
echo '--- summary ---'
ss -s 2>/dev/null | head -n 12
echo '--- conntrack ---'
cat /proc/sys/net/netfilter/nf_conntrack_count 2>/dev/null || echo 'conntrack: unavailable'
echo '--- ip addr ---'
ip -brief addr 2>/dev/null | head -n 20
echo '--- ip route ---'
ip route 2>/dev/null | head -n 20
echo '--- ip neigh ---'
ip neigh 2>/dev/null | head -n 20
echo '===K8S==='
# 节点角色自动识别（确定性信号，不靠主机名/标签猜）：
#   kube-apiserver/controller-manager/scheduler 进程或静态 Pod 清单 = 控制面；
#   kubelet 进程/unit 或 k3s-agent/rke2-agent = 工作节点；只在装包未启动 = k8s-installed。
# 集群归属优先用 CA 证书哈希（同集群同 CA），其次 kubeconfig 的 server 端点。
# kubeconfig 只 grep server/name 行：admin.conf/k3s.yaml 里有 client-key/token，绝不整文件回传。
echo "hostname: $(hostname 2>/dev/null)"
echo '--- units ---'
for u in kubelet kube-proxy k3s k3s-agent rke2-server rke2-agent k0scontroller k0sworker microk8s; do
  # systemctl is-active 对不存在的 unit 也会输出 inactive，必须先确认 unit 文件存在，
  # 否则每台机器都会被判成“装过 kubelet”。
  systemctl list-unit-files --no-legend "$u" 2>/dev/null | grep -q "^$u[.]service" || continue
  a=$(systemctl is-active "$u" 2>/dev/null)
  e=$(systemctl is-enabled "$u" 2>/dev/null)
  echo "unit: $u active=$a enabled=$e"
done
echo '--- bins ---'
for b in kubelet kubeadm kubectl crictl ctr; do
  p=$(command -v "$b" 2>/dev/null)
  [ -n "$p" ] && echo "bin: $b $p"
done
echo '--- manifests ---'
for f in /etc/kubernetes/manifests/*.yaml; do
  [ -f "$f" ] && echo "manifest: $(basename "$f")"
done
echo '--- kubeconfig identity ---'
for f in /etc/kubernetes/kubelet.conf /etc/kubernetes/admin.conf /etc/kubernetes/controller-manager.conf /etc/kubernetes/scheduler.conf /etc/rancher/k3s/k3s.yaml /etc/rancher/rke2/rke2.yaml; do
  [ -r "$f" ] || continue
  srv=$(grep -E '^[[:space:]]*server:' "$f" 2>/dev/null | head -n1 | sed 's/.*server:[[:space:]]*//')
  nm=$(grep -E '^[[:space:]]*name:' "$f" 2>/dev/null | head -n1 | sed 's/.*name:[[:space:]]*//')
  # CA 的 base64 前缀是集群级常量（托管集群常常没有 /etc/kubernetes/pki/ca.crt），
  # 只取前 24 字符做指纹；token/client-key-data 不读。
  cad=$(grep -E '^[[:space:]]*certificate-authority-data:' "$f" 2>/dev/null | head -n1 | sed 's/.*certificate-authority-data:[[:space:]]*//' | tr -d '"' | cut -c1-24)
  echo "kubeconfig: $f server=$srv name=$nm ca=$cad"
done
echo '--- ca ---'
for f in /etc/kubernetes/pki/ca.crt /etc/kubernetes/pki/etcd/ca.crt /var/lib/rancher/k3s/server/tls/server-ca.crt /var/lib/rancher/k3s/agent/client-ca.crt /var/lib/rancher/rke2/server/tls/server-ca.crt /var/lib/rancher/rke2/agent/client-ca.crt; do
  [ -r "$f" ] && echo "ca: $f $(sha256sum "$f" 2>/dev/null | cut -d' ' -f1)"
done
echo '--- runtime / cni ---'
for u in containerd cri-o crio docker; do
  systemctl list-unit-files --no-legend "$u" 2>/dev/null | grep -q "^$u[.]service" || continue
  a=$(systemctl is-active "$u" 2>/dev/null)
  echo "runtime: $u active=$a"
done
for f in /etc/cni/net.d/*; do
  [ -f "$f" ] && echo "cni: $(basename "$f")"
done
echo '--- kubelet config ---'
[ -r /var/lib/kubelet/config.yaml ] && grep -E '^(staticPodPath|clusterDNS|authentication|authorization|hostname|nodeName|hostnameOverride):' /var/lib/kubelet/config.yaml 2>/dev/null | head -n 20
echo '===CONTAINER==='
# 容器面：特权容器（privileged=true）等同宿主 root；挂载数供判断宿主目录暴露面。
if command -v docker >/dev/null 2>&1; then
  docker ps --no-trunc 2>/dev/null | head -n 25
  echo '--- privileged / net / mounts ---'
  docker ps -q 2>/dev/null | head -n 10 | while read -r c; do
    docker inspect --format '{{.Name}} privileged={{.HostConfig.Privileged}} restart={{.HostConfig.RestartPolicy.Name}} net={{.HostConfig.NetworkMode}} mounts={{len .Mounts}}' "$c" 2>/dev/null
  done
elif command -v podman >/dev/null 2>&1; then
  podman ps --no-trunc 2>/dev/null | head -n 25
  echo '--- privileged / net / mounts ---'
  podman ps -q 2>/dev/null | head -n 10 | while read -r c; do
    podman inspect --format '{{.Name}} privileged={{.HostConfig.Privileged}} restart={{.HostConfig.RestartPolicy.Name}} net={{.HostConfig.NetworkMode}} mounts={{len .Mounts}}' "$c" 2>/dev/null
  done
else
  echo 'docker/podman: unavailable'
fi
echo '===FIREWALL==='
if command -v firewall-cmd >/dev/null 2>&1; then
  systemctl is-active firewalld 2>/dev/null || echo inactive
  systemctl is-enabled firewalld 2>/dev/null || echo disabled
  echo "state: $(firewall-cmd --state 2>/dev/null)"
  echo "default-zone: $(firewall-cmd --get-default-zone 2>/dev/null)"
  firewall-cmd --list-all 2>/dev/null | head -n 40
elif command -v nft >/dev/null 2>&1; then
  echo 'backend: nftables'
  nft list ruleset 2>/dev/null | head -n 40
else
  command -v iptables >/dev/null 2>&1 && iptables -S 2>/dev/null | head -n 40 || echo 'firewall: unknown'
fi
echo '===SELINUX==='
command -v getenforce >/dev/null 2>&1 && getenforce || echo 'getenforce: unavailable'
if [ -r /etc/selinux/config ]; then grep -E '^(SELINUX|SELINUXTYPE)' /etc/selinux/config; fi
echo '===FAILED==='
systemctl --failed --no-pager 2>/dev/null | head -n 30
echo '===PROC==='
# 全量进程清单（后门分析的主料）：pid ppid user stat etimes comm args。
# args 截到 120 字符 —— Java/浏览器那类超长参数没有分析价值，还会把 AI 素材预算吃光。
if command -v ps >/dev/null 2>&1; then
  ps -eo pid,ppid,user,stat,etimes,comm,args --no-headers 2>/dev/null \
    | awk '{a=""; for(i=7;i<=NF;i++) a=a" "$i; if(length(a)>120) a=substr(a,1,120)"~"; printf "%s %s %s %s %s %s%s\n",$1,$2,$3,$4,$5,$6,a}' \
    | head -n 400
else
  # 极简系统/容器没有 procps（实测 alinux3 镜像就缺）：直接遍历 /proc 兜底。
  # 拿不到 ps 时宁可多写点代码，也不能让「进程清单为空」被当成「没有可疑进程」。
  for p in /proc/[0-9]*; do
    [ -d "$p" ] || continue
    comm=$(cat "$p/comm" 2>/dev/null) || continue
    st=$(awk '{print $3}' "$p/stat" 2>/dev/null)
    args=$(tr '\0' ' ' < "$p/cmdline" 2>/dev/null | cut -c1-120)
    [ -z "$args" ] && args="[$comm]"
    echo "${p#/proc/} - - ${st:--} - $comm $args"
  done 2>/dev/null | head -n 400
fi
# 每个进程的**真实**二进制路径：进程可以随意改写自己的 argv（ps 看到的是它想让你看的），
# 只有 /proc/<pid>/exe 指向真正在跑的文件 —— 后门判定的第一依据。
# 只回传「非发行版标准路径」与「已删除」的：标准路径下的进程本来就不会被判可疑，
# 全量回传只会白占几十 KB 预算（400 个进程里九成在 /usr 下）。
echo '--- exe (非标准路径 / 已删除) ---'
for p in /proc/[0-9]*; do
  [ -r "$p/exe" ] || continue
  e=$(readlink "$p/exe" 2>/dev/null) || continue
  case "$e" in
    *"(deleted)"*) ;;
    /usr/bin/*|/usr/sbin/*|/usr/lib/*|/usr/lib64/*|/usr/libexec/*|/bin/*|/sbin/*) continue ;;
  esac
  echo "${p#/proc/}|$e"
done 2>/dev/null | head -n 120
# 进程属于哪个 systemd unit：cgroup 路径里直接写着（/system.slice/sshd.service）。
# 有了它才能把「端口」归到「服务」名下，也才能发现「不属于任何 unit 的常驻进程」——
# 后者是后门的典型形态（不留端口、靠反连，只能从进程侧发现）。
echo '--- unit ---'
for p in /proc/[0-9]*; do
  pid="${p#/proc/}"
  u=$(awk -F/ '{for(i=NF;i>0;i--) if ($i ~ /\.(service|scope)$/) {print $i; exit}}' "$p/cgroup" 2>/dev/null | head -n1)
  [ -n "$u" ] && echo "$pid $u"
done 2>/dev/null | head -n 400
echo '===TMP==='
find /tmp /var/tmp /dev/shm -maxdepth 2 -type f -perm -u+x 2>/dev/null | head -n 40
echo '===PAM==='
for f in /etc/pam.d/system-auth /etc/pam.d/password-auth; do
  if [ -r "$f" ]; then
    echo "file: $f"
    grep -E 'pam_(faillock|pwquality|unix|tally2)' "$f" 2>/dev/null | grep -v '^#' | head -n 15
  fi
done
if [ -r /etc/security/pwquality.conf ]; then
  echo 'file: /etc/security/pwquality.conf'
  grep -v -e '^#' -e '^$' /etc/security/pwquality.conf 2>/dev/null | head -n 20
fi
echo '===HARDEN==='
sysctl kernel.randomize_va_space kernel.kptr_restrict kernel.dmesg_restrict fs.protected_hardlinks fs.protected_symlinks net.ipv4.tcp_syncookies net.ipv4.ip_forward 2>/dev/null
command -v update-crypto-policies >/dev/null 2>&1 && echo "crypto-policies: $(update-crypto-policies --show 2>/dev/null)" || echo 'crypto-policies: unavailable'
command -v chronyc >/dev/null 2>&1 && echo "chronyd: $(systemctl is-active chronyd 2>/dev/null)" || echo 'chrony: unavailable'
echo '===KERNEL==='
# 内核与落盘执行面：tainted=加载了树外/未签名模块（rootkit 第一信号）；core_pattern 管道=core 提权面；
# binfmt_misc 注册项=解释器执行面；/tmp、/dev/shm 挂载选项=落盘执行面；lsmod 供核对模块来源。
uname -r
echo "tainted: $(cat /proc/sys/kernel/tainted 2>/dev/null || echo unknown)"
echo "core_pattern: $(cat /proc/sys/kernel/core_pattern 2>/dev/null || echo unknown)"
echo "binfmt: $(ls /proc/sys/fs/binfmt_misc 2>/dev/null | grep -v -e '^register$' -e '^status$' | tr '\n' ' ')"
echo '--- mounts (tmp/shm/home/var-tmp) ---'
findmnt -no TARGET,SOURCE,FSTYPE,OPTIONS 2>/dev/null | grep -E '^/(tmp|dev/shm|home|var/tmp) ' | head -n 10
echo '--- lsmod ---'
lsmod 2>/dev/null | head -n 40
echo '===INTEGRITY==='
# 探测行是判定前提：空输出既可能是“全部一致”，也可能是非 root / rpm 4.11 不认 --nofiledigest /
# 45s 超时。没有探测行就判 ok 会把“没查成”说成“没问题”。
echo "probe: uid=$(id -u) rpm=$(command -v rpm >/dev/null 2>&1 && echo yes || echo no)"
if command -v rpm >/dev/null 2>&1; then
  if rpm --nofiledigest -q rpm >/dev/null 2>&1; then vaflag=--nofiledigest; else vaflag=; fi
  vaout=$(timeout 45 rpm -Va $vaflag --noscripts 2>/dev/null)
  varc=$?
  echo "probe: flag=${vaflag:-none} rc=$varc"
  printf '%s\n' "$vaout" | awk 'substr($0,1,1)!="." || substr($0,2,1)!="." || substr($0,6,1)!="." || substr($0,7,1)!="."' | head -n 40
  unset vaout
fi
echo '===PKG==='
# 软件包安装/升级时间线：账户库与配置文件的"同秒变更"多数能由装包解释（%pre 建系统账户），
# 这是给文件变更找归因的第一手旁证（rpm -qa --last 按安装时间倒序）。
rpm -qa --last 2>/dev/null | head -n 30
echo '===RECENT==='
# 近 7 天变更的系统文件（带时间戳，供与账户/配置/软件包时间线对齐）；空集合显式输出 none。
recent=$(timeout 45 find /usr/bin /usr/sbin /etc -xdev -type f -mtime -7 -printf '%TY-%Tm-%Td %TH:%TM %p\n' 2>/dev/null | sort | tail -n 60)
if [ -n "$recent" ]; then echo "$recent"; else echo 'none'; fi
echo '===DONE==='`

// sectionCap 单段解析后保留的上限（字节）：脚本侧已用 head 控行数，这里是兜底，
// 防 echo 异常输出把内存顶爆。
const sectionCap = 256 << 10

// ParseSections 把 ===段名=== 分段输出拆成 map；未知段落原样保留（脚本演进不断前端）。
func ParseSections(out string) sections {
	sec := ""
	outM := sections{}
	for _, raw := range strings.Split(out, "\n") {
		line := strings.TrimRight(raw, "\r")
		if name, ok := sectionHeader(line); ok {
			sec = name
			continue
		}
		if sec == "" {
			continue
		}
		cur := outM[sec]
		if len(cur)+len(line)+1 > sectionCap {
			continue
		}
		if cur == "" {
			outM[sec] = line
		} else {
			outM[sec] = cur + "\n" + line
		}
	}
	return outM
}

func sectionHeader(line string) (string, bool) {
	if !strings.HasPrefix(line, "===") || !strings.HasSuffix(line, "===") || len(line) <= 6 {
		return "", false
	}
	name := line[3 : len(line)-3]
	for _, r := range name {
		if !(r >= 'A' && r <= 'Z') {
			return "", false
		}
	}
	return name, true
}

// Section 供测试与规则层按名取段；空段返回空串。
func (s sections) Get(name string) string { return s[name] }

// sections 语义别名：规则层读的都是「主机上采回来的段落」。
type sections map[string]string

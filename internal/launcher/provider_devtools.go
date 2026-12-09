//go:build windows

package launcher

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	modIPHlpAPI             = windows.NewLazySystemDLL("iphlpapi.dll")
	procGetExtendedTcpTable = modIPHlpAPI.NewProc("GetExtendedTcpTable")
)

// DevToolsProvider provides zero-latency developer utilities:
// b64, url, json, hash, uuid, case, ip, port, kill.
type DevToolsProvider struct{}

func NewDevToolsProvider() *DevToolsProvider { return &DevToolsProvider{} }

func (p *DevToolsProvider) ID() string { return ProviderDevTools }

func (p *DevToolsProvider) Query(_ context.Context, raw string, mode Mode) []Item {
	if mode != ModeAll {
		return nil
	}
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}
	lower := strings.ToLower(s)

	switch {
	case lower == "uuid" || lower == "guid":
		return p.queryUUID()
	case lower == "ip" || lower == "localip":
		return p.queryIP()
	case lower == "port" || strings.HasPrefix(lower, "port "):
		return p.queryPorts(strings.TrimSpace(s[min(len(s), 4):]))
	case strings.HasPrefix(lower, "kill "):
		return p.queryKill(strings.TrimSpace(s[5:]))
	case strings.HasPrefix(lower, "b64 ") || strings.HasPrefix(lower, "base64 "):
		idx := strings.IndexByte(s, ' ')
		return p.queryBase64(strings.TrimSpace(s[idx+1:]))
	case strings.HasPrefix(lower, "url "):
		return p.queryURL(strings.TrimSpace(s[4:]))
	case strings.HasPrefix(lower, "json "):
		return p.queryJSON(strings.TrimSpace(s[5:]))
	case strings.HasPrefix(lower, "hash ") || strings.HasPrefix(lower, "md5 ") || strings.HasPrefix(lower, "sha256 "):
		idx := strings.IndexByte(s, ' ')
		return p.queryHash(strings.TrimSpace(s[idx+1:]))
	case strings.HasPrefix(lower, "case "):
		return p.queryCase(strings.TrimSpace(s[5:]))
	}
	return nil
}

func newUUIDv4() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func (p *DevToolsProvider) queryUUID() []Item {
	u1 := newUUIDv4()
	uCompact := strings.ReplaceAll(u1, "-", "")
	uUpper := strings.ToUpper(u1)
	return []Item{
		copyToolItem("dev:uuid:std", u1, "UUID v4 标准格式 · 回车复制", "UUID", 1050),
		copyToolItem("dev:uuid:compact", uCompact, "UUID v4 紧凑格式（无连字符）", "UUID", 1020),
		copyToolItem("dev:uuid:upper", uUpper, "UUID v4 大写格式", "UUID", 1000),
	}
}

func (p *DevToolsProvider) queryBase64(arg string) []Item {
	if arg == "" {
		return nil
	}
	enc := base64.StdEncoding.EncodeToString([]byte(arg))
	items := []Item{
		copyToolItem("dev:b64:enc", enc, "Base64 编码 · 回车复制", "Base64", 1050),
	}
	if dec, err := base64.StdEncoding.DecodeString(arg); err == nil && len(dec) > 0 && isMostlyPrintableUTF8(dec) {
		items = append([]Item{
			copyToolItem("dev:b64:dec", string(dec), "Base64 解码 · 回车复制", "Base64", 1080),
		}, items...)
	} else if dec, err := base64.RawURLEncoding.DecodeString(arg); err == nil && len(dec) > 0 && isMostlyPrintableUTF8(dec) {
		items = append([]Item{
			copyToolItem("dev:b64:urldec", string(dec), "Base64URL 解码 · 回车复制", "Base64", 1070),
		}, items...)
	}
	return items
}

func (p *DevToolsProvider) queryURL(arg string) []Item {
	if arg == "" {
		return nil
	}
	enc := url.QueryEscape(arg)
	items := []Item{
		copyToolItem("dev:url:enc", enc, "URL 编码 · 回车复制", "URL", 1040),
	}
	if dec, err := url.QueryUnescape(arg); err == nil && dec != arg {
		items = append([]Item{
			copyToolItem("dev:url:dec", dec, "URL 解码 · 回车复制", "URL", 1080),
		}, items...)
	}
	return items
}

func (p *DevToolsProvider) queryJSON(arg string) []Item {
	if arg == "" {
		return nil
	}
	var v any
	if err := json.Unmarshal([]byte(arg), &v); err != nil {
		return []Item{{
			Key:        "dev:json:err",
			ProviderID: ProviderDevTools,
			Title:      "JSON 语法错误",
			Subtitle:   err.Error(),
			Badge:      "JSON",
			IconKind:   IconCode,
			Score:      1050,
		}}
	}
	var pretty bytes.Buffer
	enc := json.NewEncoder(&pretty)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
	prettyStr := strings.TrimSpace(pretty.String())

	compactBytes, _ := json.Marshal(v)
	compactStr := string(compactBytes)

	it1 := copyToolItem("dev:json:pretty", "格式化 JSON（合法）", fmt.Sprintf("%d 字节 · 回车复制美化后的 JSON", len(prettyStr)), "JSON", 1080)
	it1.CopyText = prettyStr
	it1.Primary = func() ActionResult {
		return ActionResult{Hide: true, CopyText: prettyStr, Toast: "已复制格式化 JSON"}
	}
	it1.Preview = &Preview{Kind: PreviewCode, Title: "格式化 JSON", Body: prettyStr}

	it2 := copyToolItem("dev:json:minify", "压缩 JSON（单行）", compactStr, "JSON", 1050)
	it2.CopyText = compactStr
	it2.Primary = func() ActionResult {
		return ActionResult{Hide: true, CopyText: compactStr, Toast: "已复制压缩 JSON"}
	}
	return []Item{it1, it2}
}

func (p *DevToolsProvider) queryHash(arg string) []Item {
	if arg == "" {
		return nil
	}
	b := []byte(arg)
	m := md5.Sum(b)
	s1 := sha1.Sum(b)
	s256 := sha256.Sum256(b)
	return []Item{
		copyToolItem("dev:hash:sha256", hex.EncodeToString(s256[:]), "SHA-256 · 回车复制", "Hash", 1070),
		copyToolItem("dev:hash:md5", hex.EncodeToString(m[:]), "MD5 · 回车复制", "Hash", 1050),
		copyToolItem("dev:hash:sha1", hex.EncodeToString(s1[:]), "SHA-1 · 回车复制", "Hash", 1030),
	}
}

func (p *DevToolsProvider) queryCase(arg string) []Item {
	words := splitIdentifierWords(arg)
	if len(words) == 0 {
		return nil
	}
	lowerWords := make([]string, len(words))
	titleWords := make([]string, len(words))
	upperWords := make([]string, len(words))
	for i, w := range words {
		lw := strings.ToLower(w)
		lowerWords[i] = lw
		upperWords[i] = strings.ToUpper(w)
		if len(lw) > 0 {
			r := []rune(lw)
			r[0] = unicode.ToUpper(r[0])
			titleWords[i] = string(r)
		}
	}
	camel := lowerWords[0] + strings.Join(titleWords[1:], "")
	pascal := strings.Join(titleWords, "")
	snake := strings.Join(lowerWords, "_")
	kebab := strings.Join(lowerWords, "-")
	upperSnake := strings.Join(upperWords, "_")
	return []Item{
		copyToolItem("dev:case:camel", camel, "camelCase · 回车复制", "命名", 1070),
		copyToolItem("dev:case:pascal", pascal, "PascalCase · 回车复制", "命名", 1060),
		copyToolItem("dev:case:snake", snake, "snake_case · 回车复制", "命名", 1050),
		copyToolItem("dev:case:kebab", kebab, "kebab-case · 回车复制", "命名", 1040),
		copyToolItem("dev:case:upper", upperSnake, "UPPER_SNAKE_CASE · 回车复制", "命名", 1030),
	}
}

func splitIdentifierWords(s string) []string {
	var words []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			words = append(words, string(cur))
			cur = cur[:0]
		}
	}
	runes := []rune(s)
	for i, r := range runes {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			flush()
			continue
		}
		if i > 0 && unicode.IsUpper(r) && len(cur) > 0 && unicode.IsLower(runes[i-1]) {
			flush()
		}
		cur = append(cur, r)
	}
	flush()
	return words
}

func (p *DevToolsProvider) queryIP() []Item {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var items []Item
	score := 1060
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := ifc.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			ipNet, ok := addr.(*net.IPNet)
			if !ok || ipNet.IP == nil {
				continue
			}
			ip4 := ipNet.IP.To4()
			if ip4 == nil {
				continue
			}
			s := ip4.String()
			items = append(items, copyToolItem("dev:ip:"+s, s, ifc.Name+" · IPv4 · 回车复制", "网络", score))
			score -= 5
		}
	}
	return items
}

type procInfo struct {
	pid  uint32
	name string
}

func listProcesses() map[uint32]string {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil
	}
	defer windows.CloseHandle(snap)
	var pe windows.ProcessEntry32
	pe.Size = uint32(unsafe.Sizeof(pe))
	out := make(map[uint32]string, 256)
	if err := windows.Process32First(snap, &pe); err != nil {
		return out
	}
	for {
		out[pe.ProcessID] = windows.UTF16ToString(pe.ExeFile[:])
		if err := windows.Process32Next(snap, &pe); err != nil {
			break
		}
	}
	return out
}

func terminatePID(pid uint32) error {
	h, err := windows.OpenProcess(windows.PROCESS_TERMINATE, false, pid)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	return windows.TerminateProcess(h, 1)
}

func (p *DevToolsProvider) queryKill(filter string) []Item {
	procs := listProcesses()
	var list []procInfo
	for pid, name := range procs {
		if pid <= 4 {
			continue
		}
		list = append(list, procInfo{pid: pid, name: name})
	}
	sort.Slice(list, func(i, j int) bool {
		return strings.ToLower(list[i].name) < strings.ToLower(list[j].name)
	})
	var items []Item
	for _, pr := range list {
		sc := 900
		var idx []int
		if filter != "" {
			ok, msc, mi := MatchText(filter, pr.name)
			if !ok && !strings.Contains(strconv.Itoa(int(pr.pid)), filter) {
				continue
			}
			if ok {
				sc = msc + 200
				idx = mi
			}
		}
		pid := pr.pid
		name := pr.name
		items = append(items, Item{
			Key:          fmt.Sprintf("dev:kill:%d", pid),
			ProviderID:   ProviderDevTools,
			Title:        name,
			Subtitle:     fmt.Sprintf("PID %d", pid),
			Badge:        "结束进程",
			IconKind:     IconSystem,
			MatchIndices:  idx,
			Score:         sc,
			CopyText:      strconv.Itoa(int(pid)),
			ConfirmPrompt: fmt.Sprintf("结束进程 %s (PID %d)", name, pid),
			Primary: func() ActionResult {
				if err := terminatePID(pid); err != nil {
					return ActionResult{Err: fmt.Errorf("结束 %s (PID %d) 失败: %w", name, pid, err)}
				}
				return ActionResult{Hide: true, Toast: fmt.Sprintf("已结束 %s (PID %d)", name, pid)}
			},
		})
		if len(items) >= 20 {
			break
		}
	}
	return items
}

type mibTcpRowOwnerPid struct {
	State      uint32
	LocalAddr  uint32
	LocalPort  uint32
	RemoteAddr uint32
	RemotePort uint32
	OwningPid  uint32
}

type mibTcp6RowOwnerPid struct {
	LocalAddr     [16]byte
	LocalScopeId  uint32
	LocalPort     uint32
	RemoteAddr    [16]byte
	RemoteScopeId uint32
	RemotePort    uint32
	State         uint32
	OwningPid     uint32
}

func queryTcpListenerTable(af uintptr) []byte {
	const tcpTableOwnerPidListener = 3
	var size uint32
	_, _, _ = procGetExtendedTcpTable.Call(0, uintptr(unsafe.Pointer(&size)), 1, af, tcpTableOwnerPidListener, 0)
	if size == 0 {
		return nil
	}
	buf := make([]byte, size+1024)
	sz := uint32(len(buf))
	r1, _, _ := procGetExtendedTcpTable.Call(uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&sz)), 1, af, tcpTableOwnerPidListener, 0)
	if r1 != 0 || sz < 4 {
		return nil
	}
	return buf[:sz]
}

func (p *DevToolsProvider) queryPorts(filter string) []Item {
	const (
		afInet  = 2
		afInet6 = 23
	)
	procs := listProcesses()
	type portEntry struct {
		port uint16
		addr string
		pid  uint32
		proc string
	}
	seen := make(map[string]struct{}, 64)
	var entries []portEntry
	addEntry := func(port uint16, addr string, pid uint32) {
		procName := procs[pid]
		if procName == "" {
			procName = fmt.Sprintf("PID %d", pid)
		}
		key := fmt.Sprintf("%d:%d", port, pid)
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		entries = append(entries, portEntry{port: port, addr: addr, pid: pid, proc: procName})
	}

	if buf := queryTcpListenerTable(afInet); len(buf) >= 4 {
		num := int(binary.LittleEndian.Uint32(buf[0:4]))
		rowSize := int(unsafe.Sizeof(mibTcpRowOwnerPid{}))
		for i := range num {
			off := 4 + i*rowSize
			if off+rowSize > len(buf) {
				break
			}
			row := (*mibTcpRowOwnerPid)(unsafe.Pointer(&buf[off]))
			port := uint16((row.LocalPort&0xFF)<<8 | ((row.LocalPort >> 8) & 0xFF))
			ip := net.IPv4(byte(row.LocalAddr), byte(row.LocalAddr>>8), byte(row.LocalAddr>>16), byte(row.LocalAddr>>24)).String()
			addEntry(port, ip, row.OwningPid)
		}
	}
	if buf6 := queryTcpListenerTable(afInet6); len(buf6) >= 4 {
		num := int(binary.LittleEndian.Uint32(buf6[0:4]))
		rowSize := int(unsafe.Sizeof(mibTcp6RowOwnerPid{}))
		for i := range num {
			off := 4 + i*rowSize
			if off+rowSize > len(buf6) {
				break
			}
			row := (*mibTcp6RowOwnerPid)(unsafe.Pointer(&buf6[off]))
			port := uint16((row.LocalPort&0xFF)<<8 | ((row.LocalPort >> 8) & 0xFF))
			ip := "[" + net.IP(row.LocalAddr[:]).String() + "]"
			addEntry(port, ip, row.OwningPid)
		}
	}

	sort.Slice(entries, func(i, j int) bool { return entries[i].port < entries[j].port })

	var items []Item
	fl := strings.ToLower(filter)
	for _, e := range entries {
		portStr := strconv.Itoa(int(e.port))
		if fl != "" && !strings.Contains(portStr, fl) && !strings.Contains(strings.ToLower(e.proc), fl) {
			continue
		}
		pid := e.pid
		pname := filepath.Base(e.proc)
		listenAddr := fmt.Sprintf("%s:%d", e.addr, e.port)
		items = append(items, Item{
			Key:                    fmt.Sprintf("dev:port:%d:%d", e.port, pid),
			ProviderID:             ProviderDevTools,
			Title:                  fmt.Sprintf(":%d  —  %s", e.port, pname),
			Subtitle:               fmt.Sprintf("%s · PID %d  (Ctrl+Enter 结束进程)", listenAddr, pid),
			Badge:                  "端口",
			IconKind:               IconCode,
			Score:                  1020,
			CopyText:               listenAddr,
			SecondaryConfirmPrompt: fmt.Sprintf("结束占用 :%d 的 %s (PID %d)", e.port, pname, pid),
			Primary: func() ActionResult {
				return ActionResult{Hide: true, CopyText: listenAddr, Toast: "已复制监听地址"}
			},
			Secondary: func() ActionResult {
				if err := terminatePID(pid); err != nil {
					return ActionResult{Err: err}
				}
				return ActionResult{Hide: true, Toast: fmt.Sprintf("已结束占用 :%d 的 %s (PID %d)", e.port, pname, pid)}
			},
		})
		if len(items) >= 25 {
			break
		}
	}
	return items
}

func copyToolItem(key, value, subtitle, badge string, score int) Item {
	val := value
	return Item{
		Key:        key,
		ProviderID: ProviderDevTools,
		Title:      val,
		Subtitle:   subtitle,
		Badge:      badge,
		IconKind:   IconCode,
		Score:      score,
		CopyText:   val,
		Primary: func() ActionResult {
			return ActionResult{Hide: true, CopyText: val, Toast: "已复制到剪贴板"}
		},
	}
}

func isMostlyPrintableUTF8(b []byte) bool {
	if len(b) == 0 {
		return false
	}
	bad := 0
	for _, r := range string(b) {
		if r == unicode.ReplacementChar || (r < 0x20 && r != '\n' && r != '\r' && r != '\t') {
			bad++
		}
	}
	return bad*10 <= len(b)
}

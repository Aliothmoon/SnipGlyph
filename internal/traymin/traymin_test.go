package traymin

import (
	"encoding/json"
	"testing"
)

func TestIsProtectedShellWindow(t *testing.T) {
	protected := [][2]string{
		{"Progman", "explorer.exe"},
		{"WorkerW", "explorer.exe"},
		{"Shell_TrayWnd", "explorer.exe"},
		{"Shell_SecondaryTrayWnd", "explorer.exe"},
		{"NotifyIconOverflowWindow", "explorer.exe"},
		{"Windows.UI.Core.CoreWindow", "StartMenuExperienceHost.exe"},
		{"Windows.UI.Core.CoreWindow", "SearchHost.exe"},
	}
	for _, tc := range protected {
		if !IsProtectedShellWindow(tc[0], tc[1]) {
			t.Errorf("expected protected shell window (%q, %q)", tc[0], tc[1])
		}
	}

	allowed := [][2]string{
		{"Chrome_WidgetWin_1", "chrome.exe"},
		{"CASCADIA_HOSTING_WINDOW_CLASS", "WindowsTerminal.exe"},
		{"ApplicationFrameWindow", "ApplicationFrameHost.exe"},
		{"CabinetWClass", "explorer.exe"}, // File Explorer folder window IS allowed!
	}
	for _, tc := range allowed {
		if IsProtectedShellWindow(tc[0], tc[1]) {
			t.Errorf("normal app window (%q, %q) must not be blocked", tc[0], tc[1])
		}
	}
}

func TestComputeParkPositionOutsideVirtualScreen(t *testing.T) {
	// Dual-monitor setup with left monitor at negative X (-1920..0) and right 4K monitor (0..3840).
	vLeft, vTop, vWidth, vHeight := -1920, 0, 5760, 2160
	px, py := ComputeParkPosition(vLeft, vTop, vWidth, vHeight, 1200, 800)

	if RectOverlapsVirtualScreen(px, py, px+1200, py+800, vLeft, vTop, vWidth, vHeight) {
		t.Fatalf("parked rect (%d,%d..%d,%d) overlaps virtual screen", px, py, px+1200, py+800)
	}
	// Must NOT use Win32's magic iconic coordinate (-32000) which makes apps think they are minimized.
	if px <= -30000 || py <= -30000 {
		t.Fatalf("parked coordinates (%d,%d) must avoid Win32 iconic range <= -30000", px, py)
	}
}

func TestIsSameBootSession(t *testing.T) {
	if !IsSameBootSession(1700000000, 1700000004) {
		t.Error("jitter within 30s should count as same boot session")
	}
	if IsSameBootSession(1700000000, 1700000500) {
		t.Error("500s boot epoch shift must be treated as a reboot")
	}
	if IsSameBootSession(0, 1700000000) {
		t.Error("zero saved boot epoch must return false")
	}
}

func TestFormatTrayTooltip(t *testing.T) {
	got := formatTrayTooltip("Go Build — PowerShell", "WindowsTerminal.exe")
	if got == "" || len([]rune(got)) > 120 {
		t.Fatalf("unexpected tooltip %q", got)
	}
	longTitle := "这是一个非常非常长的窗口标题测试用来验证系统托盘提示文本不会被截断超界" +
		"这是一个非常非常长的窗口标题测试用来验证系统托盘提示文本不会被截断超界" +
		"这是一个非常非常长的窗口标题测试用来验证系统托盘提示文本不会被截断超界"
	trimmed := formatTrayTooltip(longTitle, "chrome.exe")
	if len([]rune(trimmed)) > 120 {
		t.Fatalf("tooltip exceeded safe UTF-16 length: %d runes", len([]rune(trimmed)))
	}
}

func TestPersistedWindowTabWasDeleted(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want bool
	}{
		// Live entry converted to classic: the sticky DeleteTab must still be undone on recovery.
		{"converted classic", `{"mode":0,"tab_deleted":true}`, true},
		{"plain classic", `{"mode":0}`, false},
		// State files written before tab_deleted existed: live mode always called DeleteTab.
		{"legacy live", `{"mode":1}`, true},
	}
	for _, tc := range cases {
		var p persistedWindow
		if err := json.Unmarshal([]byte(tc.raw), &p); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got := p.tabWasDeleted(); got != tc.want {
			t.Errorf("%s: tabWasDeleted() = %v, want %v", tc.name, got, tc.want)
		}
	}
}

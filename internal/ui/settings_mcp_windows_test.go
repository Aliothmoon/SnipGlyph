package ui

import (
	"testing"
	"time"

	"SnipGlyph/internal/config"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/i18n"
)

// TestSettingsMCPPermissionsGPU: the MCP tool group switches show only while the server is
// on, and flipping one saves it.
func TestSettingsMCPPermissionsGPU(t *testing.T) {
	requireUITests(t)
	clipStore, _ := clipFixture(t)
	cfg := config.Default()
	cfg.Suite.MCP.Enabled = true
	var ws *Workspace
	var wsErr error
	Do(func() {
		ws, wsErr = NewWorkspace(WorkspaceOptions{
			ClipStore:     clipStore,
			CurrentConfig: func() config.Config { return cfg },
			SaveSettings: func(c config.Config, _ bool) ([]string, error) {
				cfg = c
				return nil, nil
			},
		})
		if wsErr == nil {
			ws.holdOpen = true
			ws.OpenPage(PageSettings)
		}
	})
	if wsErr != nil {
		t.Fatal(wsErr)
	}
	defer Do(func() { ws.Dispose() })

	const aiTab = 5
	Do(func() {
		ws.setP.subTabs.SetTabs(ws.setP.subTabs.Labels, aiTab, theme.Current())
		ws.setP.subTabs.OnSelect(aiTab)
	})
	time.Sleep(350 * time.Millisecond)

	// permissionRows counts the switch rows and returns the scroll offset of the MCP header.
	permissionRows := func() (n int, headerOffset float32) {
		p := ws.setP
		p.layoutControls()
		perms := []*widget.Toggle{p.mcpScreenTog, p.mcpClipTog, p.mcpFilesTog, p.mcpTransTog, p.mcpPinTog}
		for _, r := range p.rows {
			if r.header == i18n.Tr("本机 MCP 服务") {
				headerOffset = r.rect.Y - p.contentRect.Y + p.scroller.Offset()
			}
			for _, tg := range perms {
				if r.tog == tg {
					n++
				}
			}
		}
		return n, headerOffset
	}

	var n int
	var headerY float32
	Do(func() { n, headerY = permissionRows() })
	if n != 5 {
		t.Fatalf("MCP on: %d permission rows, want 5", n)
	}
	Do(func() {
		ws.setP.scroller.SetImmediate(headerY)
		ws.invalidate()
	})
	time.Sleep(200 * time.Millisecond)
	Do(func() { snapWindowIfRequested(t, ws.win, "settings_mcp_permissions.png") })

	Do(func() {
		tg := ws.setP.mcpClipTog
		tg.SetChecked(false, theme.Current())
		tg.OnChange(false)
	})
	time.Sleep(3 * settingsSaveSoon)
	var mcp config.MCPSettings
	Do(func() { mcp = cfg.Suite.MCP })
	if mcp.AllowClipboard || !mcp.AllowScreen || !mcp.AllowFiles || !mcp.AllowTranslate || !mcp.AllowPin {
		t.Fatalf("after turning clipboard off: %+v", mcp)
	}

	Do(func() {
		tg := ws.setP.mcpTog
		tg.SetChecked(false, theme.Current())
		tg.OnChange(false)
		n, _ = permissionRows()
	})
	if n != 0 {
		t.Fatalf("MCP off: %d permission rows, want 0", n)
	}
}

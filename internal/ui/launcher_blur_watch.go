//go:build windows

package ui

import (
	"time"

	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/winapi"
)

func (l *Launcher) stopBlurWatch() {
	if l.watchStop != nil {
		close(l.watchStop)
		l.watchStop = nil
	}
}

func (l *Launcher) startBlurWatch() {
	l.stopBlurWatch()
	if l.win == nil || l.win.Closed() {
		return
	}
	hwnd := l.win.HWND()
	stop := make(chan struct{})
	l.watchStop = stop
	fgInitial := host.ForegroundWindow()
	everFG := (fgInitial == hwnd)
	shownAt := l.shownAt

	go func() {
		ticker := time.NewTicker(35 * time.Millisecond)
		defer ticker.Stop()

		const (
			vkLButton = 0x01
			vkRButton = 0x02
			vkMButton = 0x04
		)
		anyMouseDown := func() bool {
			for _, vk := range []uintptr{vkLButton, vkRButton, vkMButton} {
				if s, _, _ := winapi.GetAsyncKeyState.Call(vk); s&0x8000 != 0 {
					return true
				}
			}
			return false
		}
		// Wait until any mouse button held during trigger (e.g. clicking Settings/Tray button) is released.
		prevDown := anyMouseDown()
		mouseArmed := !prevDown
		lastNotifiedFG := uintptr(0)

		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				if time.Since(shownAt) < 110*time.Millisecond {
					d := anyMouseDown()
					if !d {
						mouseArmed = true
					}
					prevDown = d
					continue
				}
				fg := host.ForegroundWindow()
				if fg == hwnd {
					everFG = true
					lastNotifiedFG = 0
				}
				down := anyMouseDown()
				if !mouseArmed {
					if !down {
						mouseArmed = true
					}
					prevDown = down
					continue
				}

				// Edge-trigger clicks and foreground transitions so we never flood the UI message queue.
				clickEdge := down && !prevDown
				prevDown = down
				fgChangedAway := ((everFG && fg != hwnd) || (!everFG && fg != 0 && fg != fgInitial && fg != hwnd)) && fg != lastNotifiedFG
				if fgChangedAway {
					lastNotifiedFG = fg
				}

				if fgChangedAway || clickEdge {
					pt := host.CursorPos()
					clicked := clickEdge
					Post(func() {
						if l.disposed || l.win == nil || !l.win.Visible() || l.win.HWND() != hwnd || l.suppressHide || l.regOpen || l.ed.IMEComposing() {
							return
						}
						// If a context menu is open, keep open when focus/click is inside the menu or launcher.
						if widget.IsMenuOpen() {
							if mw := widget.ActiveMenuWindow(); mw != nil {
								curFG := host.ForegroundWindow()
								if curFG == mw.HWND() || curFG == hwnd {
									if !clicked || pt.In(mw.BoundsPx()) || pt.In(l.win.BoundsPx()) {
										return
									}
								}
							}
						}
						if clicked {
							if pt.In(l.win.BoundsPx()) {
								return
							}
							l.Hide()
							return
						}
						// Foreground moved away from launcher
						curFG := host.ForegroundWindow()
						if curFG != hwnd {
							l.Hide()
						}
					})
				}
			}
		}
	}()
}

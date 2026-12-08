//go:build windows

package viewer

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"SnipGlyph/internal/fluent/icons"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/save"
)

type undoOpKind uint8

const (
	undoRename undoOpKind = iota
	undoMove
	undoDelete
)

type viewerUndoEntry struct {
	kind       undoOpKind
	origPath   string
	newPath    string // for rename & move
	backupPath string // for delete restore
}

func (v *Window) beginUndoOp() bool {
	v.undoMu.Lock()
	defer v.undoMu.Unlock()
	if v.undoClosed {
		return false
	}
	v.undoWG.Add(1)
	return true
}

func (v *Window) endUndoOp() {
	v.undoWG.Done()
}

func (v *Window) ensureUndoDir() (string, error) {
	v.undoMu.Lock()
	defer v.undoMu.Unlock()
	if v.undoClosed {
		return "", os.ErrClosed
	}
	if v.undoBackupDir != "" {
		return v.undoBackupDir, nil
	}
	dir, err := os.MkdirTemp("", "snipglyph-viewer-undo-*")
	if err != nil {
		return "", err
	}
	v.undoBackupDir = dir
	return dir, nil
}

func (v *Window) cleanupUndoDir() {
	v.undoMu.Lock()
	v.undoClosed = true
	dir := v.undoBackupDir
	v.undoBackupDir = ""
	v.undoMu.Unlock()
	v.undoStack = nil
	if dir != "" {
		// Wait for in-flight backup/undo goroutines off the UI thread before removing backups.
		go func() {
			v.undoWG.Wait()
			_ = os.RemoveAll(dir)
		}()
	}
}

func (v *Window) pushUndo(e viewerUndoEntry) {
	v.undoStack = append(v.undoStack, e)
	if len(v.undoStack) > 40 {
		old := v.undoStack[0]
		if old.backupPath != "" {
			_ = os.Remove(old.backupPath)
		}
		v.undoStack = v.undoStack[1:]
	}
}

// backupForRecycleDelete snapshots file bytes into the session undo folder BEFORE recycling,
// enabling instant 1-keystroke Ctrl+Z restoration inside SnipGlyph.
func (v *Window) backupForRecycleDelete(path string) string {
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) == 0 || len(raw) > 128<<20 {
		return ""
	}
	dir, err := v.ensureUndoDir()
	if err != nil {
		return ""
	}
	var rnd [6]byte
	_, _ = rand.Read(rnd[:])
	dst := filepath.Join(dir, fmt.Sprintf("%s_%s", hex.EncodeToString(rnd[:]), filepath.Base(path)))
	if os.WriteFile(dst, raw, 0o644) != nil {
		return ""
	}
	return dst
}

// actionUndo restores the most recent Rename, Move, or Recycle Delete (`Ctrl+Z`).
func (v *Window) actionUndo() {
	if len(v.undoStack) == 0 {
		v.toast(i18n.Tr("没有可撤销的文件操作"))
		return
	}
	ent := v.undoStack[len(v.undoStack)-1]
	v.undoStack = v.undoStack[:len(v.undoStack)-1]

	if !v.beginUndoOp() {
		return
	}
	go func() {
		defer v.endUndoOp()
		var err error
		var label string
		switch ent.kind {
		case undoRename:
			err = os.Rename(ent.newPath, ent.origPath)
			label = i18n.Tr("已撤销重命名：") + filepath.Base(ent.origPath)
		case undoMove:
			err = moveFileCrossVolume(ent.newPath, ent.origPath)
			label = i18n.Tr("已撤销移动：") + filepath.Base(ent.origPath)
		case undoDelete:
			var data []byte
			data, err = os.ReadFile(ent.backupPath)
			if err == nil {
				err = save.WriteFileAtomic(ent.origPath, data, false)
				_ = os.Remove(ent.backupPath)
			}
			label = i18n.Tr("已恢复删除文件：") + filepath.Base(ent.origPath)
		}
		host.Post(func() {
			if v.closed {
				return
			}
			if err != nil {
				v.toast(i18n.Tr("撤销失败：") + err.Error())
				return
			}
			v.toast(label)
			v.LoadFiles([]string{ent.origPath})
		})
	}()
}

func moveFileCrossVolume(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	if err := save.WriteFileAtomic(dst, data, false); err != nil {
		return err
	}
	return os.Remove(src)
}

func (v *Window) favoriteFoldersList() []string {
	if len(v.triageFolders) == 0 {
		v.triageFolders = append([]string(nil), v.settings.FavoriteFolders...)
		if len(v.triageFolders) == 0 {
			home, _ := os.UserHomeDir()
			for _, sub := range []string{"Desktop", "Pictures", "Downloads", "Documents"} {
				p := filepath.Join(home, sub)
				if st, err := os.Stat(p); err == nil && st.IsDir() {
					v.triageFolders = append(v.triageFolders, p)
				}
			}
		}
	}
	return v.triageFolders
}

func (v *Window) openTriageModal() {
	if v.curEntry.Path == "" && len(v.selectedDiskPaths()) == 0 {
		v.toast(i18n.Tr("仅支持分拣本地磁盘文件"))
		return
	}
	_ = v.favoriteFoldersList()
	v.triageActive = true
	v.win.Invalidate()
}

func (v *Window) actionTriageToSlot(slot int, copyMode bool) {
	dirs := v.favoriteFoldersList()
	if slot < 0 || slot >= len(dirs) {
		return
	}
	v.actionTriageToDir(dirs[slot], copyMode)
}

func (v *Window) actionTriageToDir(dstDir string, copyMode bool) {
	paths := v.selectedDiskPaths()
	if len(paths) == 0 && v.curEntry.Path != "" {
		paths = []string{v.curEntry.Path}
	}
	if len(paths) == 0 {
		return
	}
	v.triageActive = false
	v.win.Invalidate()

	go func() {
		moved := 0
		var movedOps []viewerUndoEntry
		var movedPaths []string
		for _, src := range paths {
			if strings.EqualFold(filepath.Clean(filepath.Dir(src)), filepath.Clean(dstDir)) {
				continue
			}
			base := filepath.Base(src)
			ext := filepath.Ext(base)
			stem := strings.TrimSuffix(base, ext)
			dst := filepath.Join(dstDir, base)
			for i := 1; i < 10000; i++ {
				if _, err := os.Stat(dst); os.IsNotExist(err) {
					break
				}
				dst = filepath.Join(dstDir, fmt.Sprintf("%s_%d%s", stem, i, ext))
			}
			if copyMode {
				data, err := os.ReadFile(src)
				if err != nil {
					continue
				}
				if save.WriteFileAtomic(dst, data, false) == nil {
					moved++
				}
			} else {
				if moveFileCrossVolume(src, dst) == nil {
					moved++
					movedPaths = append(movedPaths, src)
					movedOps = append(movedOps, viewerUndoEntry{kind: undoMove, origPath: src, newPath: dst})
				}
			}
		}
		host.Post(func() {
			if v.closed {
				return
			}
			for _, op := range movedOps {
				v.pushUndo(op)
			}
			if !copyMode && len(movedPaths) > 0 {
				for _, p := range movedPaths {
					v.col.RemoveByPath(p)
				}
				v.selectedKeys = make(map[string]bool)
				v.loadCurrentEntry(true)
			}
			if moved > 0 {
				if copyMode {
					v.toast(i18n.Trf("已复制 %d 个文件至 %s", moved, filepath.Base(dstDir)))
				} else {
					v.toast(i18n.Trf("已移动 %d 个文件至 %s (Ctrl+Z 可撤销)", moved, filepath.Base(dstDir)))
				}
			}
		})
	}()
}

func (v *Window) actionDeleteSelected() {
	paths := v.selectedDiskPaths()
	if len(paths) == 0 {
		return
	}
	if !v.beginUndoOp() {
		return
	}
	go func() {
		defer v.endUndoOp()
		var ops []viewerUndoEntry
		var deleted []string
		for _, p := range paths {
			bak := v.backupForRecycleDelete(p)
			if RecycleFile(p) == nil {
				deleted = append(deleted, p)
				if bak != "" {
					ops = append(ops, viewerUndoEntry{kind: undoDelete, origPath: p, backupPath: bak})
				}
			} else if bak != "" {
				_ = os.Remove(bak)
			}
		}
		host.Post(func() {
			if v.closed {
				return
			}
			for _, op := range ops {
				v.pushUndo(op)
			}
			for _, p := range deleted {
				v.col.RemoveByPath(p)
			}
			v.selectedKeys = make(map[string]bool)
			if len(deleted) > 0 {
				v.toast(i18n.Trf("已移至回收站 %d 个文件 (Ctrl+Z 可撤销)", len(deleted)))
				v.loadCurrentEntry(true)
			}
		})
	}()
}

func (v *Window) drawTriageModal(c *gfx.Canvas, th *theme.Theme) {
	if !v.triageActive {
		return
	}
	w, h := c.Width(), c.Height()
	c.FillRect(gfx.Rect{W: w, H: h}, th.Palette.Scrim)

	dirs := v.favoriteFoldersList()
	cardW := min(float32(420), w-32)
	rowH := float32(34)
	cardH := float32(106) + float32(min(9, len(dirs)))*rowH
	card := gfx.Rect{X: (w - cardW) * 0.5, Y: (h - cardH) * 0.5, W: cardW, H: cardH}
	v.triageCardRect = card
	v.triageRowRects = v.triageRowRects[:0]

	c.DrawShadow(card, 10, 0.34)
	c.DrawFluentSurface(card, 10, th.Palette.Flyout, th.Palette.StrokeStrong, th.Palette.Bevel, th.Dark)

	// Header + Move/Copy mode pill
	title := i18n.Tr("快速分拣至收藏文件夹 (按 1-9 直达)")
	drawTxt(c, th, title, gfx.Rect{X: card.X + 16, Y: card.Y + 12, W: card.W - 110, H: 26}, 13, 600, th.Palette.Ink, gfx.AlignLeading, gfx.VAlignCenter, false)

	modeLbl := i18n.Tr("模式: 移动")
	if v.triageCopyMode {
		modeLbl = i18n.Tr("模式: 复制")
	}
	v.triageModeRect = gfx.Rect{X: card.Right() - 94, Y: card.Y + 12, W: 78, H: 26}
	c.FillRoundedRect(v.triageModeRect, 6, th.Palette.Accent.WithAlpha(0.18))
	drawTxt(c, th, modeLbl, v.triageModeRect, 11, 600, th.Palette.Accent, gfx.AlignCenter, gfx.VAlignCenter, false)

	y := card.Y + 48
	for i := 0; i < min(9, len(dirs)); i++ {
		rr := gfx.Rect{X: card.X + 12, Y: y, W: card.W - 24, H: rowH - 4}
		v.triageRowRects = append(v.triageRowRects, rr)
		bg := th.Palette.Control
		if rr.Contains(v.hoverX, v.hoverY) {
			bg = th.Palette.SelectedBg
		}
		c.FillRoundedRect(rr, 6, bg)

		// Number badge 1..9
		numR := gfx.Rect{X: rr.X + 6, Y: rr.Y + 5, W: 20, H: 20}
		c.FillRoundedRect(numR, 4, th.Palette.Accent)
		drawTxt(c, th, fmt.Sprintf("%d", i+1), numR, 11, 700, th.Palette.OnAccent, gfx.AlignCenter, gfx.VAlignCenter, false)

		icons.Draw(c, icons.Folder, gfx.Rect{X: numR.Right() + 8, Y: rr.Y + 7, W: 16, H: 16}, th.Palette.Ink2)
		drawTxt(c, th, filepath.Base(dirs[i]), gfx.Rect{X: numR.Right() + 30, Y: rr.Y, W: 110, H: rr.H}, 12, 600, th.Palette.Ink, gfx.AlignLeading, gfx.VAlignCenter, false)
		drawTxt(c, th, dirs[i], gfx.Rect{X: numR.Right() + 144, Y: rr.Y, W: max(40, rr.Right()-numR.Right()-152), H: rr.H}, 10.5, 400, th.Palette.Ink3, gfx.AlignTrailing, gfx.VAlignCenter, false)
		y += rowH
	}

	// Footer: [+ 添加收藏文件夹] + [选择其他目录…]
	v.triageAddRect = gfx.Rect{X: card.X + 12, Y: card.Bottom() - 42, W: (card.W - 32) * 0.5, H: 30}
	v.triagePickRect = gfx.Rect{X: v.triageAddRect.Right() + 8, Y: card.Bottom() - 42, W: (card.W - 32) * 0.5, H: 30}
	for _, pair := range []struct {
		r   gfx.Rect
		txt string
	}{
		{v.triageAddRect, i18n.Tr("+ 添加收藏文件夹")},
		{v.triagePickRect, i18n.Tr("浏览其他文件夹…")},
	} {
		bg := th.Palette.Control
		if pair.r.Contains(v.hoverX, v.hoverY) {
			bg = th.Palette.ControlHover
		}
		c.FillRoundedRect(pair.r, 6, bg)
		c.StrokeRoundedRect(pair.r, 6, th.Palette.Stroke, 1)
		drawTxt(c, th, pair.txt, pair.r, 11.5, 500, th.Palette.Ink, gfx.AlignCenter, gfx.VAlignCenter, false)
	}
}

func (v *Window) handleTriageEvent(ev host.Event) bool {
	if !v.triageActive {
		return false
	}
	switch ev.Kind {
	case host.EventKeyDown:
		if ev.VK == 0x1B { // Esc
			v.triageActive = false
			v.win.Invalidate()
			return true
		}
		if ev.VK >= '1' && ev.VK <= '9' {
			v.actionTriageToSlot(int(ev.VK-'1'), v.triageCopyMode)
			return true
		}
		if ev.VK == 0x09 { // Tab switches Move/Copy
			v.triageCopyMode = !v.triageCopyMode
			v.win.Invalidate()
			return true
		}
	case host.EventMouseMove:
		v.hoverX, v.hoverY = ev.X, ev.Y
		v.win.Invalidate()
		return true
	case host.EventMouseDown:
		if ev.Button != host.ButtonLeft {
			return true
		}
		if !v.triageCardRect.Contains(ev.X, ev.Y) {
			v.triageActive = false
			v.win.Invalidate()
			return true
		}
		if v.triageModeRect.Contains(ev.X, ev.Y) {
			v.triageCopyMode = !v.triageCopyMode
			v.win.Invalidate()
			return true
		}
		for i, rr := range v.triageRowRects {
			if rr.Contains(ev.X, ev.Y) {
				v.actionTriageToSlot(i, v.triageCopyMode)
				return true
			}
		}
		if v.triageAddRect.Contains(ev.X, ev.Y) {
			if v.triagePickBusy {
				return true
			}
			v.triagePickBusy = true
			owner := v.win.HWND()
			go func() {
				dir, ok, _ := save.ShowFolderPickerDialog(owner, "", i18n.Tr("添加收藏分拣文件夹"))
				host.Post(func() {
					v.triagePickBusy = false
					if v.closed || !ok || dir == "" {
						return
					}
					v.triageFolders = append(v.favoriteFoldersList(), dir)
					v.win.Invalidate()
				})
			}()
			return true
		}
		if v.triagePickRect.Contains(ev.X, ev.Y) {
			if v.triagePickBusy {
				return true
			}
			v.triagePickBusy = true
			owner := v.win.HWND()
			copyMode := v.triageCopyMode
			initDir := v.col.Dir()
			go func() {
				dir, ok, _ := save.ShowFolderPickerDialog(owner, initDir, i18n.Tr("选择目标文件夹"))
				host.Post(func() {
					v.triagePickBusy = false
					if v.closed || !ok || dir == "" {
						return
					}
					v.actionTriageToDir(dir, copyMode)
				})
			}()
			return true
		}
		return true
	}
	return true
}

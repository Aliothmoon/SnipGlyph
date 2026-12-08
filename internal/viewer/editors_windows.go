//go:build windows

package viewer

import (
	"fmt"
	"image"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"SnipGlyph/internal/save"
)

// ExternalEditor represents one discovered or configured external image editor slot.
type ExternalEditor struct {
	Name string
	Path string
}

// DiscoverExternalEditors returns up to 8 available Windows image editors, prioritizing custom paths first.
func DiscoverExternalEditors(custom []string) []ExternalEditor {
	var out []ExternalEditor
	seen := map[string]bool{}
	add := func(name, p string) {
		p = strings.TrimSpace(p)
		if p == "" {
			return
		}
		clean := filepath.Clean(p)
		key := strings.ToLower(clean)
		if seen[key] {
			return
		}
		if st, err := os.Stat(clean); err != nil || st.IsDir() {
			return
		}
		seen[key] = true
		if name == "" {
			name = strings.TrimSuffix(filepath.Base(clean), filepath.Ext(clean))
		}
		out = append(out, ExternalEditor{Name: name, Path: clean})
	}

	for _, c := range custom {
		add("", c)
	}

	pf := os.Getenv("ProgramFiles")
	pf86 := os.Getenv("ProgramFiles(x86)")
	localApp := os.Getenv("LOCALAPPDATA")

	candidates := []struct {
		name  string
		paths []string
		globs []string
		exe   string
	}{
		{
			name:  "Adobe Photoshop",
			globs: []string{filepath.Join(pf, "Adobe", "Adobe Photoshop*", "Photoshop.exe")},
		},
		{
			name:  "Paint.NET",
			paths: []string{filepath.Join(pf, "paint.net", "paintdotnet.exe")},
		},
		{
			name: "GIMP",
			globs: []string{
				filepath.Join(pf, "GIMP *", "bin", "gimp-*.exe"),
				filepath.Join(localApp, "Programs", "GIMP *", "bin", "gimp-*.exe"),
			},
		},
		{
			name: "Aseprite",
			paths: []string{
				filepath.Join(pf, "Aseprite", "Aseprite.exe"),
				filepath.Join(pf86, "Steam", "steamapps", "common", "Aseprite", "Aseprite.exe"),
			},
		},
		{
			name:  "Krita",
			paths: []string{filepath.Join(pf, "Krita (x64)", "bin", "krita.exe")},
		},
		{
			name: "Affinity Photo",
			paths: []string{
				filepath.Join(pf, "Affinity", "Photo 2", "Photo.exe"),
				filepath.Join(pf, "Affinity", "Photo", "Photo.exe"),
			},
		},
		{
			name: "VS Code",
			paths: []string{
				filepath.Join(localApp, "Programs", "Microsoft VS Code", "Code.exe"),
				filepath.Join(pf, "Microsoft VS Code", "Code.exe"),
			},
		},
		{
			name: "IrfanView",
			paths: []string{
				filepath.Join(pf, "IrfanView", "i_view64.exe"),
				filepath.Join(pf86, "IrfanView", "i_view32.exe"),
			},
		},
		{
			name: "Microsoft Paint",
			exe:  "mspaint.exe",
		},
	}

	for _, cand := range candidates {
		if len(out) >= 8 {
			break
		}
		found := false
		for _, p := range cand.paths {
			if p != "" {
				if st, err := os.Stat(p); err == nil && !st.IsDir() {
					add(cand.name, p)
					found = true
					break
				}
			}
		}
		if found {
			continue
		}
		for _, g := range cand.globs {
			if matches, err := filepath.Glob(g); err == nil && len(matches) > 0 {
				for i := len(matches) - 1; i >= 0; i-- {
					if !strings.Contains(strings.ToLower(filepath.Base(matches[i])), "console") {
						add(cand.name, matches[i])
						found = true
						break
					}
				}
				if found {
					break
				}
			}
		}
		if !found && cand.exe != "" {
			if lp, err := exec.LookPath(cand.exe); err == nil {
				add(cand.name, lp)
			}
		}
	}
	return out
}

// LaunchExternalEditor opens filePath (or a temporary PNG of fallbackImg when in-memory) in ed.
func LaunchExternalEditor(ed ExternalEditor, filePath string, fallbackImg *image.NRGBA) error {
	target := strings.TrimSpace(filePath)
	if target == "" {
		if fallbackImg == nil {
			return fmt.Errorf("no image to open")
		}
		tmp, err := os.CreateTemp("", "snipglyph-edit-*.png")
		if err != nil {
			return err
		}
		tmpPath := tmp.Name()
		_ = tmp.Close()
		res, err := save.Export(save.ExportSource{Image: fallbackImg}, save.DefaultExportOptions(save.FormatPNG))
		if err != nil {
			_ = os.Remove(tmpPath)
			return err
		}
		if err := os.WriteFile(tmpPath, res.Data, 0o644); err != nil {
			_ = os.Remove(tmpPath)
			return err
		}
		target = tmpPath
	}
	return exec.Command(ed.Path, target).Start()
}

// OpenWithSystemDialog opens the Windows "Open With..." shell dialog for filePath.
func OpenWithSystemDialog(filePath string) error {
	abs, err := filepath.Abs(strings.TrimSpace(filePath))
	if err != nil {
		return err
	}
	return exec.Command("rundll32.exe", "shell32.dll,OpenAs_RunDLL", abs).Start()
}

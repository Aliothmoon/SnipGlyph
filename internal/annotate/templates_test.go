package annotate

import (
	"path/filepath"
	"testing"
)

func TestTemplateLibraryPersistenceSearchAndInstantiate(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "templates.json")

	lib, err := LoadTemplates(path)
	if err != nil || len(lib.Templates) != 0 {
		t.Fatalf("LoadTemplates empty failed: err=%v len=%d", err, len(lib.Templates))
	}

	items := []*Item{
		{Tool: ToolGeometry, GeoShape: ShapeRect, Rect: RectF{X: 120, Y: 80, W: 60, H: 40}, Color: Color{R: 255, A: 255}, StrokeWidth: 2},
		{Tool: ToolText, Text: "BUG", Rect: RectF{X: 130, Y: 90, W: 40, H: 20}, FontSize: 16},
	}
	tpl := lib.Add("Bug Callout", []string{"qa", "review"}, items)
	if err := lib.Save(path); err != nil {
		t.Fatalf("Save failed: %v", err)
	}

	reloaded, err := LoadTemplates(path)
	if err != nil || len(reloaded.Templates) != 1 {
		t.Fatalf("reload mismatch: err=%v len=%d", err, len(reloaded.Templates))
	}
	if hits := reloaded.Search("review"); len(hits) != 1 || hits[0].ID != tpl.ID {
		t.Fatalf("Search('review') failed: %+v", hits)
	}
	if hits := reloaded.Search("missing"); len(hits) != 0 {
		t.Fatalf("Search('missing') expected 0, got %d", len(hits))
	}

	placed := InstantiateTemplate(reloaded.Templates[0], Pt{X: 300, Y: 200})
	if len(placed) != 2 || placed[0].Rect.X != 300 || placed[0].Rect.Y != 200 {
		t.Fatalf("InstantiateTemplate unexpected coords: %+v", placed[0].Rect)
	}
	if !reloaded.Delete(tpl.ID) || len(reloaded.Templates) != 0 {
		t.Fatal("Delete failed")
	}
}

package annotate

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// AnnotationTemplate is a reusable, editable local template consisting of normalized items.
type AnnotationTemplate struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Tags      []string  `json:"tags,omitempty"`
	Items     []Item    `json:"items"`
	CreatedAt time.Time `json:"created_at"`
}

// TemplateLibrary persists and queries user-saved local annotation templates.
type TemplateLibrary struct {
	Templates []AnnotationTemplate `json:"templates"`
}

// LoadTemplates reads the JSON template library from path (returning an empty library if absent).
func LoadTemplates(path string) (*TemplateLibrary, error) {
	lib := &TemplateLibrary{}
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return lib, nil
		}
		return nil, err
	}
	if len(raw) == 0 {
		return lib, nil
	}
	if err := json.Unmarshal(raw, lib); err != nil {
		return nil, err
	}
	return lib, nil
}

// Save writes the template library atomically to path.
func (l *TemplateLibrary) Save(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(l, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Add normalizes the provided items relative to their combined top-left corner and adds a template.
func (l *TemplateLibrary) Add(name string, tags []string, items []*Item) AnnotationTemplate {
	minX, minY := float32(1e9), float32(1e9)
	for _, it := range items {
		if it == nil {
			continue
		}
		b := ItemGizmoBounds(it)
		if b.X < minX {
			minX = b.X
		}
		if b.Y < minY {
			minY = b.Y
		}
	}
	if minX > 1e8 {
		minX, minY = 0, 0
	}
	norm := make([]Item, 0, len(items))
	for _, it := range items {
		if it == nil {
			continue
		}
		cp := it.Clone()
		cp.ID = 0
		cp.Translate(-minX, -minY)
		norm = append(norm, *cp)
	}
	tpl := AnnotationTemplate{
		ID:        fmt.Sprintf("tpl_%d", time.Now().UnixNano()),
		Name:      strings.TrimSpace(name),
		Tags:      append([]string(nil), tags...),
		Items:     norm,
		CreatedAt: time.Now(),
	}
	l.Templates = append(l.Templates, tpl)
	return tpl
}

// Delete removes the template with matching ID and returns true if found.
func (l *TemplateLibrary) Delete(id string) bool {
	for i, t := range l.Templates {
		if t.ID == id {
			l.Templates = append(l.Templates[:i], l.Templates[i+1:]...)
			return true
		}
	}
	return false
}

// Search filters templates case-insensitively across Name and Tags.
func (l *TemplateLibrary) Search(query string) []AnnotationTemplate {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return append([]AnnotationTemplate(nil), l.Templates...)
	}
	var out []AnnotationTemplate
	for _, t := range l.Templates {
		if strings.Contains(strings.ToLower(t.Name), q) {
			out = append(out, t)
			continue
		}
		for _, tag := range t.Tags {
			if strings.Contains(strings.ToLower(tag), q) {
				out = append(out, t)
				break
			}
		}
	}
	return out
}

// InstantiateTemplate clones a template's items translated so their top-left aligns with `at`.
func InstantiateTemplate(tpl AnnotationTemplate, at Pt) []*Item {
	out := make([]*Item, 0, len(tpl.Items))
	for i := range tpl.Items {
		cp := tpl.Items[i].Clone()
		cp.ID = 0
		cp.Translate(at.X, at.Y)
		out = append(out, cp)
	}
	return out
}

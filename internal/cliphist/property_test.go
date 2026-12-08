package cliphist

import (
	"context"
	"fmt"
	"math/rand/v2"
	"path/filepath"
	"testing"
)

// TestPropertyCliphistStateMachine covers commits:
//   - 5e867ec / 81dd682: GIF magic header detection & animated preservation
//   - 666d9f3: vertical partitioning (List metadata independent of heavy PNG blobs)
//   - 5ff476e: OCR text indexing, filters, AllTabs, pagination consistency
//   - Counterexample #1: re-copying an image with empty Text preserves indexed OCR text
//   - Counterexample #2: MoveTo / CopyTo into DefaultTab respects retention limit
func TestPropertyCliphistStateMachine(t *testing.T) {
	ctx := context.Background()
	st, err := Open(filepath.Join(t.TempDir(), FileName), 8)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	const limit = 8
	st.SetLimit(limit)
	workTab, err := st.AddTab(ctx, "Work")
	if err != nil {
		t.Fatal(err)
	}

	rng := rand.New(rand.NewPCG(20261208, 8))
	sources := []string{"chrome.exe", "code.exe", "notepad.exe", "wecom.exe"}

	// Counterexample #1 explicit property: Image OCR text MUST survive repeated image copies.
	imgHash := hash(Image, []byte("fake-png-bytes-1"))
	imgID, err := st.Record(ctx, Item{
		Kind:   Image,
		PNG:    []byte("fake-png-bytes-1"),
		Width:  320,
		Height: 240,
		Source: "chrome.exe",
		Hash:   imgHash,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateOCRText(ctx, imgID, "FATAL_ERR_98765_TIMEOUT"); err != nil {
		t.Fatal(err)
	}
	// Re-copy the exact same screenshot (empty incoming Text).
	imgID2, err := st.Record(ctx, Item{
		Kind:   Image,
		PNG:    []byte("fake-png-bytes-1"),
		Width:  320,
		Height: 240,
		Source: "chrome.exe",
		Hash:   imgHash,
	})
	if err != nil {
		t.Fatal(err)
	}
	if imgID2 != imgID {
		t.Fatalf("dedup failed: got id %d, want %d", imgID2, imgID)
	}
	found, err := st.ListFiltered(ctx, DefaultTab, "FATAL_ERR_98765", Filter{}, 20)
	if err != nil || len(found) != 1 || found[0].ID != imgID {
		t.Fatalf("Counterexample #1 regression: OCR text wiped on image re-copy (found=%+v, err=%v)", found, err)
	}

	// Property: DefaultTab can NEVER be deleted.
	if err := st.DeleteTab(ctx, DefaultTab); err == nil {
		t.Fatalf("DeleteTab(DefaultTab) unexpectedly succeeded")
	}

	// Track pinned IDs in DefaultTab to prove pinned items are never evicted by limit.
	pinnedIDs := map[int64]bool{}

	for step := 0; step < 160; step++ {
		src := sources[rng.IntN(len(sources))]
		switch rng.IntN(7) {
		case 0, 1: // Record text
			body := fmt.Sprintf("item-%d-tok%03d", step, rng.IntN(100))
			if rng.IntN(3) == 0 {
				body = "https://example.com/" + body
			}
			if _, err := st.Record(ctx, Item{
				Kind:   Text,
				Text:   body,
				Source: src,
				Hash:   hash(Text, []byte(body)),
			}); err != nil {
				t.Fatalf("step %d Record text: %v", step, err)
			}
		case 2: // Record GIF with GIF89a header (commit 5e867ec / 81dd682)
			raw := append([]byte("GIF89a"), byte(step), byte(step>>8), 1, 2, 3, 4)
			id, err := st.Record(ctx, Item{
				Kind:   Image,
				PNG:    raw,
				Width:  64,
				Height: 64,
				Source: src,
				Hash:   hash(Image, raw),
			})
			if err != nil {
				t.Fatalf("step %d Record GIF: %v", step, err)
			}
			sums, err := st.ListFiltered(ctx, DefaultTab, "", Filter{Kind: Image}, 50)
			if err != nil {
				t.Fatal(err)
			}
			seen := false
			for _, sm := range sums {
				if sm.ID == id {
					seen = true
					if !sm.Animated {
						t.Fatalf("step %d: GIF89a item id=%d not marked Animated=true", step, id)
					}
				}
			}
			if !seen {
				t.Fatalf("step %d: newly recorded GIF id=%d missing from Image filter", step, id)
			}
		case 3: // Pin/unpin a random item in DefaultTab
			items, _ := st.List(ctx, DefaultTab, "", 100)
			if len(items) > 0 {
				pick := items[rng.IntN(len(items))]
				if pick.Pinned {
					if err := st.SetPinned(ctx, pick.ID, false); err != nil {
						t.Fatal(err)
					}
					delete(pinnedIDs, pick.ID)
				} else if len(pinnedIDs) < 3 {
					if err := st.SetPinned(ctx, pick.ID, true); err != nil {
						t.Fatal(err)
					}
					pinnedIDs[pick.ID] = true
				}
			}
		case 4: // Move an unpinned item to Work tab and back to DefaultTab (Counterexample #2!)
			items, _ := st.List(ctx, DefaultTab, "", 100)
			for _, it := range items {
				if !it.Pinned {
					if err := st.MoveTo(ctx, it.ID, workTab.ID); err != nil {
						t.Fatalf("step %d MoveTo Work: %v", step, err)
					}
					break
				}
			}
		case 5: // CopyTo / MoveTo from Work back into DefaultTab must respect DefaultTab limit!
			workItems, _ := st.List(ctx, workTab.ID, "", 100)
			if len(workItems) > 0 {
				pick := workItems[rng.IntN(len(workItems))]
				if rng.IntN(2) == 0 {
					if _, err := st.CopyTo(ctx, pick.ID, DefaultTab); err != nil {
						t.Fatalf("step %d CopyTo DefaultTab: %v", step, err)
					}
				} else {
					if err := st.MoveTo(ctx, pick.ID, DefaultTab); err != nil {
						t.Fatalf("step %d MoveTo DefaultTab: %v", step, err)
					}
				}
			}
		case 6: // Verify pagination equivalence (Codex #3)
			full, err := st.ListFiltered(ctx, DefaultTab, "", Filter{AllTabs: true}, 200)
			if err != nil {
				t.Fatal(err)
			}
			var paged []Summary
			for off := 0; ; off += 3 {
				chunk, err := st.ListFiltered(ctx, DefaultTab, "", Filter{AllTabs: true, Offset: off}, 3)
				if err != nil {
					t.Fatal(err)
				}
				paged = append(paged, chunk...)
				if len(chunk) < 3 {
					break
				}
			}
			if len(paged) != len(full) {
				t.Fatalf("step %d: paged len %d != full len %d", step, len(paged), len(full))
			}
			for i := range full {
				if paged[i].ID != full[i].ID {
					t.Fatalf("step %d: paged[%d].ID=%d != full[%d].ID=%d", step, i, paged[i].ID, i, full[i].ID)
				}
			}
		}

		// Invariant checks after EVERY step:
		defItems, err := st.List(ctx, DefaultTab, "", 200)
		if err != nil {
			t.Fatal(err)
		}
		unpinned := 0
		present := map[int64]bool{}
		for _, sm := range defItems {
			present[sm.ID] = true
			if !sm.Pinned {
				unpinned++
			}
		}
		if unpinned > limit {
			t.Fatalf("step %d: DefaultTab unpinned count %d exceeded limit %d", step, unpinned, limit)
		}
		for pid := range pinnedIDs {
			if !present[pid] {
				t.Fatalf("step %d: pinned item %d was evicted from DefaultTab", step, pid)
			}
		}
	}
}

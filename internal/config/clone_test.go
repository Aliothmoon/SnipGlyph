package config

import "testing"

// A clone shares no slice with the original: changing the original in place (as the UI
// thread does) leaves a clone read by another goroutine as it was.
func TestCloneSharesNoSlices(t *testing.T) {
	c := Default()
	c.Launcher.Shortcuts = []LauncherShortcut{{ID: "a", Name: "A", Keywords: []string{"k"}}}
	c.Suite.Cloud.Profiles = []CloudProfile{{ID: "r2", Bucket: "b"}}
	cp := c.Clone()

	c.Launcher.Shortcuts[0].Name = "changed"
	c.Launcher.Shortcuts[0].Keywords[0] = "changed"
	c.Suite.Cloud.Profiles[0].Bucket = "changed"
	if cp.Launcher.Shortcuts[0].Name != "A" || cp.Launcher.Shortcuts[0].Keywords[0] != "k" || cp.Suite.Cloud.Profiles[0].Bucket != "b" {
		t.Fatalf("clone changed with the original: %+v %+v", cp.Launcher.Shortcuts, cp.Suite.Cloud.Profiles)
	}
	if cp.Launcher.Enabled != c.Launcher.Enabled || cp.Suite.Recorder.FPS != c.Suite.Recorder.FPS {
		t.Fatal("clone lost plain values")
	}
}

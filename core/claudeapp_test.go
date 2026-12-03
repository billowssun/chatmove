package core

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The new machine is signed in to a different account than the old one, and
// also still has the old account's folder: imported list entries must go to
// the signed-in account, or the app does not show them.
func TestClaudeMetaGoesToSignedInAccount(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("APPDATA", filepath.Join(tmp, "Roaming"))
	t.Setenv("LOCALAPPDATA", filepath.Join(tmp, "Local"))
	app := filepath.Join(tmp, "Local", "Claude-Data", "claude_test")
	root := filepath.Join(app, "claude-code-sessions")
	oldDir := filepath.Join(root, "old-acct", "org-a")
	newDir := filepath.Join(root, "new-acct", "org-b")
	for _, d := range []string{oldDir, newDir} {
		os.MkdirAll(d, 0755)
	}
	os.WriteFile(filepath.Join(app, "config.json"), []byte(`{"lastKnownAccountUuid":"new-acct"}`), 0644)
	// The old account's folder was used more recently: it must still lose.
	os.WriteFile(filepath.Join(oldDir, "local_x.json"), []byte(`{"cliSessionId":"x"}`), 0644)
	past := time.Now().Add(-time.Hour)
	os.Chtimes(newDir, past, past)

	// The conversation is also listed under the old account here: that does
	// not count, the app would not show it.
	os.WriteFile(filepath.Join(oldDir, "local_s1.json"), []byte(`{"cliSessionId":"sid-1"}`), 0644)

	rw := &lineRewriter{}
	rw.addPath(`D:\proj`, `E:\迁移\proj`)
	obj := map[string]any{
		"sessionId": "local_s1", "cliSessionId": "sid-1", "cwd": `D:\proj`,
		"folderPlace":  map[string]any{"cwd": `D:\proj`, "realPath": `D:\proj`},
		"shellFolders": []any{`D:\proj\out`},
		"turnOpenAt":   float64(1),
	}
	n, err := writeClaudeMeta([]claudeMetaImport{{rel: "old-acct/org-a", obj: obj, sid: "sid-1", cwd: `E:\迁移\proj`, rw: rw}}, loadClaudeApp())
	if err != nil || n != 1 {
		t.Fatalf("wrote %d, err %v", n, err)
	}
	b, err := os.ReadFile(filepath.Join(newDir, "local_s1.json"))
	if err != nil {
		t.Fatalf("entry not in the signed-in account's list: %v", err)
	}
	var got struct {
		Cwd          string
		FolderPlace  struct{ Cwd, RealPath string }
		ShellFolders []string
		TurnOpenAt   *float64
	}
	json.Unmarshal(b, &got)
	if got.Cwd != `E:\迁移\proj` || got.FolderPlace.Cwd != got.Cwd || got.FolderPlace.RealPath != got.Cwd {
		t.Errorf("folders not moved: %s", b)
	}
	if len(got.ShellFolders) != 1 || got.ShellFolders[0] != `E:\迁移\proj\out` {
		t.Errorf("shellFolders not moved: %v", got.ShellFolders)
	}
	if got.TurnOpenAt != nil {
		t.Errorf("runtime field kept: %s", b)
	}

	// Importing again changes nothing.
	if n, err := writeClaudeMeta([]claudeMetaImport{{rel: "old-acct/org-a", obj: obj, sid: "sid-1", cwd: `E:\迁移\proj`, rw: rw}}, loadClaudeApp()); n != 0 || err != nil {
		t.Errorf("second write: %d %v", n, err)
	}
}

// Signed in, but the account has no list folder yet: say so instead of
// writing into another account's list.
func TestClaudeMetaNoListYet(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("APPDATA", filepath.Join(tmp, "Roaming"))
	t.Setenv("LOCALAPPDATA", filepath.Join(tmp, "Local"))
	app := filepath.Join(tmp, "Local", "Claude-Data", "claude_test")
	os.MkdirAll(filepath.Join(app, "claude-code-sessions", "old-acct", "org-a"), 0755)
	os.WriteFile(filepath.Join(app, "config.json"), []byte(`{"lastKnownAccountUuid":"new-acct"}`), 0644)
	_, err := writeClaudeMeta([]claudeMetaImport{{rel: "old-acct/org-a", obj: map[string]any{"sessionId": "local_s"}, sid: "s", cwd: `E:\p`}}, loadClaudeApp())
	if err != errClaudeNoList {
		t.Fatalf("got %v", err)
	}
}

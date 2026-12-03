package core

import (
	"archive/zip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExportOnlyPicked(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("APPDATA", filepath.Join(tmp, "Roaming")) // no desktop app
	t.Setenv("LOCALAPPDATA", filepath.Join(tmp, "Local"))
	write := func(p, s string) {
		os.MkdirAll(filepath.Dir(p), 0755)
		if err := os.WriteFile(p, []byte(s), 0644); err != nil {
			t.Fatal(err)
		}
	}
	src := Paths{filepath.Join(tmp, ".claude"), filepath.Join(tmp, ".codex")}
	conv := func(proj, sid, prompt string) {
		dir := filepath.Join(tmp, "work", proj)
		write(filepath.Join(dir, "main.txt"), proj)
		cwd := strings.ReplaceAll(dir, `\`, `\\`)
		pd := filepath.Join(src.ClaudeDir, "projects", claudeProjectName(dir))
		write(filepath.Join(pd, sid+".jsonl"), `{"type":"user","cwd":"`+cwd+`","message":{"role":"user","content":"`+prompt+`"}}`+"\n")
		write(filepath.Join(pd, sid, "subagents", "a.jsonl"), "{}\n")
		write(filepath.Join(pd, "memory", "MEMORY.md"), proj)
	}
	a, b := "aaaaaaaa-0000-0000-0000-000000000001", "bbbbbbbb-0000-0000-0000-000000000002"
	conv("alpha", a, "first prompt of alpha")
	conv("beta", b, "beta prompt")

	list, err := ListConversations(AppClaude, src)
	if err != nil || len(list) != 2 {
		t.Fatalf("listed %v %v", list, err)
	}
	for _, c := range list {
		if c.ID == a && (c.Title != "first prompt of alpha" || c.Group != "alpha") {
			t.Errorf("row %+v", c)
		}
	}

	zipPath := filepath.Join(tmp, "c.zip")
	res, err := Export(AppClaude, src, zipPath, []string{a}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Sessions != 1 || res.Folders != 1 {
		t.Errorf("exported %d conversations, %d folders", res.Sessions, res.Folders)
	}
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	var names []string
	for _, f := range zr.File {
		names = append(names, f.Name)
	}
	all := strings.Join(names, "\n")
	for _, want := range []string{a + ".jsonl", a + "/subagents/a.jsonl", "alpha/main.txt", "memory/MEMORY.md"} {
		if !strings.Contains(all, want) {
			t.Errorf("missing %s in\n%s", want, all)
		}
	}
	if strings.Contains(all, b) || strings.Contains(all, "beta") {
		t.Errorf("unpicked conversation packed:\n%s", all)
	}
}

// A file the conversation wrote outside its project moves under the picked
// folder, and the conversation's link to it follows.
func TestOutputLinksFollow(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("APPDATA", filepath.Join(tmp, "Roaming"))
	t.Setenv("LOCALAPPDATA", filepath.Join(tmp, "Local"))
	proj, out := filepath.Join(tmp, "work", "proj"), filepath.Join(tmp, "elsewhere", "out.png")
	os.MkdirAll(proj, 0755)
	os.MkdirAll(filepath.Dir(out), 0755)
	os.WriteFile(filepath.Join(proj, "a.txt"), []byte("a"), 0644)
	os.WriteFile(out, []byte("png"), 0644)
	esc := func(s string) string { return strings.ReplaceAll(s, `\`, `\\`) }
	src := Paths{filepath.Join(tmp, "old", ".claude"), filepath.Join(tmp, "old", ".codex")}
	sid := "cccccccc-0000-0000-0000-000000000003"
	tx := `{"type":"user","cwd":"` + esc(proj) + `","message":{"content":"hi"}}` + "\n" +
		`{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Write","input":{"file_path":"` + esc(out) + `"}}]}}` + "\n"
	pd := filepath.Join(src.ClaudeDir, "projects", claudeProjectName(proj))
	os.MkdirAll(pd, 0755)
	os.WriteFile(filepath.Join(pd, sid+".jsonl"), []byte(tx), 0644)

	zipPath := filepath.Join(tmp, "c.zip")
	if res, err := Export(AppClaude, src, zipPath, nil, nil); err != nil || res.Outputs != 1 {
		t.Fatalf("export: %+v %v", res, err)
	}
	dst := Paths{filepath.Join(tmp, "new", ".claude"), filepath.Join(tmp, "new", ".codex")}
	target := filepath.Join(tmp, "迁移")
	if _, err := Import(AppClaude, dst, zipPath, target, nil); err != nil {
		t.Fatal(err)
	}
	newProj := filepath.Join(target, "proj")
	b, err := os.ReadFile(filepath.Join(dst.ClaudeDir, "projects", claudeProjectName(newProj), sid+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), esc(out)) || strings.Contains(string(b), esc(proj)+`"`) {
		t.Errorf("old paths left:\n%s", b)
	}
	var moved string
	filepath.WalkDir(filepath.Join(target, outputFolderName), func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && d.Name() == "out.png" {
			moved = p
		}
		return nil
	})
	if moved == "" || !strings.Contains(string(b), esc(moved)) {
		t.Errorf("link not pointing at the moved file %q:\n%s", moved, b)
	}
}

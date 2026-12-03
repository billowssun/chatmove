package core

import (
	"bufio"
	"database/sql"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// Moves a few of this machine's smallest real conversations to a sandbox
// that looks like a new computer signed in to a different Claude account,
// and checks what the apps will read there: the sidebar entry, the
// transcript, the project files, and that every file a conversation links
// to opens on the new machine. Source folders are only read. Opt in with
// CHATMOVE_SMALL_TEST=1.
func TestSmallRealMigration(t *testing.T) {
	if os.Getenv("CHATMOVE_SMALL_TEST") == "" {
		t.Skip("set CHATMOVE_SMALL_TEST=1")
	}
	src := DefaultPaths()
	oldHome, _ := os.UserHomeDir()
	tmp, _ := os.MkdirTemp(`D:\`, "chatmove-small") // outside the user folder, like another disk
	if os.Getenv("CHATMOVE_KEEP") == "" {
		defer os.RemoveAll(tmp)
	} else {
		t.Logf("sandbox kept at %s", tmp)
	}
	runningCodexCheck = func() ([]string, error) { return nil, nil }

	// Pick small conversations: per app, per mode, one in a project and one
	// without, whose working folder is small enough to copy quickly.
	picked := map[App][]Conversation{}
	srcMeta := map[string]map[string]any{}
	for _, app := range []App{AppClaude, AppCodex} {
		list, err := ListConversations(app, src)
		if err != nil {
			t.Fatal(err)
		}
		seen := map[string]bool{}
		sort.Slice(list, func(i, j int) bool { return folderSize(list[i].Folder) < folderSize(list[j].Folder) })
		for _, c := range list {
			kind := c.Mode + "/" + map[bool]string{true: "chat", false: "project"}[c.Group == noProjectGroup]
			if seen[kind] || folderSize(c.Folder) > 30<<20 {
				continue
			}
			seen[kind] = true
			picked[app] = append(picked[app], c)
			t.Logf("%s picked [%s] %s | %s | %s", app, kind, c.Title, c.Group, c.Folder)
		}
	}
	if m := loadClaudeApp(); true {
		for _, c := range picked[AppClaude] {
			if f := m.live[c.ID].File; f != "" {
				b, _ := os.ReadFile(f)
				obj := map[string]any{}
				json.Unmarshal(b, &obj)
				srcMeta[c.ID] = obj
			}
		}
	}
	srcTx := map[string]string{} // conversation -> its transcript / rollout here
	files, _ := newMapper(src.config(AppClaude)).scan()
	for rel, f := range files {
		if sid := sessionID(AppClaude, rel); sid != "" && (srcTx[sid] == "" || f.size > files[srcTx[sid]].size) {
			srcTx[sid] = rel
		}
	}
	for sid, rel := range srcTx {
		srcTx[sid] = files[rel].abs
	}
	cfiles, _ := newMapper(src.config(AppCodex)).scan()
	for rel, f := range cfiles {
		if id := sessionID(AppCodex, rel); id != "" {
			srcTx[id] = f.abs
		}
	}

	zips := map[App]string{}
	for app, list := range picked {
		var ids []string
		for _, c := range list {
			ids = append(ids, c.ID)
		}
		zips[app] = filepath.Join(tmp, string(app)+".zip")
		res, err := Export(app, src, zips[app], ids, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("%s export: %d conversations, %d folders, %d other files, zip %s", app, res.Sessions, res.Folders, res.Outputs, Human(res.Bytes))
	}

	// The new computer: another user folder, signed in to another account.
	home := filepath.Join(tmp, "newhome")
	target := filepath.Join(tmp, "迁移")
	appData, localAppData := filepath.Join(home, "AppData", "Roaming"), filepath.Join(home, "AppData", "Local")
	claudeApp := filepath.Join(localAppData, "Claude-Data", "claude_test")
	listDir := filepath.Join(claudeApp, "claude-code-sessions", "new-account", "new-org")
	os.MkdirAll(listDir, 0755)
	os.WriteFile(filepath.Join(claudeApp, "config.json"), []byte(`{"lastKnownAccountUuid":"new-account"}`), 0644)
	if c := findCodex(); c != "" {
		t.Setenv("PATH", filepath.Dir(c)+string(os.PathListSeparator)+os.Getenv("PATH"))
	}
	t.Setenv("USERPROFILE", home)
	t.Setenv("APPDATA", appData)
	t.Setenv("LOCALAPPDATA", localAppData)
	dst := Paths{filepath.Join(home, ".claude"), filepath.Join(home, ".codex")}
	moves := map[App]map[string]string{} // old folder -> new, as each import left the map
	for _, app := range []App{AppClaude, AppCodex} {
		res, err := Import(app, dst, zips[app], target, nil)
		if err != nil {
			t.Fatal(err)
		}
		moves[app] = map[string]string{}
		if b, err := os.ReadFile(filepath.Join(target, relocateMapName)); err == nil {
			m := map[string]string{}
			json.Unmarshal(b, &m)
			moves[app] = m
		}
		t.Logf("%s import: +%d files, %d list entries, note=%q", app, res.Added, res.Listed, res.Note)
		if app == AppCodex && res.Note != "" {
			t.Errorf("codex: %s", res.Note)
		}
	}

	// ---- Claude: the sidebar entry, the transcript, the links
	for _, c := range picked[AppClaude] {
		name := "claude " + c.Title
		metas, _ := filepath.Glob(filepath.Join(listDir, "local_*.json"))
		var meta map[string]any
		var metaRaw []byte
		for _, f := range metas {
			b, _ := os.ReadFile(f)
			m := map[string]any{}
			if json.Unmarshal(b, &m) == nil && str(m["cliSessionId"]) == c.ID {
				meta, metaRaw = m, b
			}
		}
		if meta == nil {
			t.Errorf("%s: not in the signed-in account's list", name)
			continue
		}
		if want := str(srcMeta[c.ID]["title"]); str(meta["title"]) != want {
			t.Errorf("%s: title %q, want %q", name, str(meta["title"]), want)
		}
		cwd := str(meta["cwd"])
		if !dirExists(cwd) {
			t.Errorf("%s: working folder %s does not exist", name, cwd)
		}
		if strings.Contains(string(metaRaw), string(jsonEsc(oldHome+`\`))) || strings.Contains(string(metaRaw), string(jsonEsc(c.Folder))+`"`) {
			t.Errorf("%s: list entry still points at the old machine:\n%s", name, metaRaw)
		}
		if c.Group != noProjectGroup && filesIn(cwd) != filesIn(c.Folder) {
			t.Errorf("%s: project folder has %d files, the old one %d", name, filesIn(cwd), filesIn(c.Folder))
		}
		tx := filepath.Join(dst.ClaudeDir, "projects", claudeProjectName(cwd), c.ID+".jsonl")
		if !fileExists(tx) {
			t.Errorf("%s: transcript not where Claude looks for it (%s)", name, tx)
			continue
		}
		checkLinks(t, name, srcTx[c.ID], tx, oldHome, home, moves[AppClaude])
	}

	// ---- Codex: the database row, the sidebar place, the links
	db, err := sql.Open("sqlite", filepath.Join(dst.CodexDir, "state_5.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	after, _ := ListConversations(AppCodex, dst)
	byID := map[string]Conversation{}
	for _, c := range after {
		byID[c.ID] = c
	}
	for _, c := range picked[AppCodex] {
		name := "codex " + c.Title
		got, ok := byID[c.ID]
		switch {
		case !ok:
			t.Errorf("%s: not in the new sidebar", name)
			continue
		case got.Title != c.Title || got.Mode != c.Mode || got.Group != c.Group:
			t.Errorf("%s: sidebar shows %q in %s/%s, want %q in %s/%s", name, got.Title, got.Mode, got.Group, c.Title, c.Mode, c.Group)
		}
		if !dirExists(got.Folder) {
			t.Errorf("%s: working folder %s does not exist", name, got.Folder)
		}
		if c.Group != noProjectGroup && filesIn(got.Folder) != filesIn(c.Folder) {
			t.Errorf("%s: project folder has %d files, the old one %d", name, filesIn(got.Folder), filesIn(c.Folder))
		}
		var rollout string
		db.QueryRow(`select rollout_path from threads where id = ?`, c.ID).Scan(&rollout)
		if !fileExists(rollout) && fileExists(rollout+".zst") {
			rollout += ".zst"
		}
		checkLinks(t, name, srcTx[c.ID], rollout, oldHome, home, moves[AppCodex])
	}

	// Again: nothing changes.
	for _, app := range []App{AppClaude, AppCodex} {
		if res, err := Import(app, dst, zips[app], target, nil); err != nil || res.Added+res.Updated+res.Listed != 0 {
			t.Errorf("%s: second import changed things: %+v %v", app, res, err)
		}
	}
}

var winPathRe = regexp.MustCompile(`(?i)(?:\\\\\?\\)?[a-z]:[\\/][^"<>|*?\r\n\t()\[\]` + "`" + `]*`)

// paths lists the absolute paths in each line of a transcript, as written
// (JSON-decoded strings, so one path per match).
func transcriptPaths(t *testing.T, path string) [][]string {
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	r, done, err := openRollout(path, f)
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	var out [][]string
	br := bufio.NewReaderSize(r, 1<<20)
	for {
		line, err := br.ReadBytes('\n')
		if len(line) > 0 {
			var v any
			var ps []string
			if json.Unmarshal(line, &v) == nil {
				walkStrings(v, func(s string) {
					for _, m := range winPathRe.FindAllString(s, -1) {
						ps = append(ps, strings.ReplaceAll(m, "/", `\`)) // links may use forward slashes
					}
				})
			}
			out = append(out, ps)
		}
		if err == io.EOF || err != nil {
			return out
		}
	}
}

func walkStrings(v any, fn func(string)) {
	switch t := v.(type) {
	case string:
		fn(t)
	case []any:
		for _, x := range t {
			walkStrings(x, fn)
		}
	case map[string]any:
		for _, x := range t {
			walkStrings(x, fn)
		}
	}
}

// checkLinks checks a moved transcript the way the user meets it: the same
// number of lines, and every file or folder it names that exists on the old
// machine inside a moved folder opens at its new place. Paths named only in
// passing (system programs, other folders never packed) are counted apart.
func checkLinks(t *testing.T, name, oldTx, newTx, oldHome, newHome string, moves map[string]string) {
	if oldTx == "" || newTx == "" {
		t.Errorf("%s: transcript missing (%q -> %q)", name, oldTx, newTx)
		return
	}
	before, after := transcriptPaths(t, oldTx), transcriptPaths(t, newTx)
	if len(before) != len(after) {
		t.Errorf("%s: %d lines, the old transcript has %d", name, len(after), len(before))
		return
	}
	olds := make([]string, 0, len(moves))
	for o := range moves {
		olds = append(olds, o)
	}
	sort.Slice(olds, func(i, j int) bool { return len(olds[i]) > len(olds[j]) })
	newPlace := func(p string) (string, bool) {
		for _, o := range olds {
			if strings.EqualFold(p, o) {
				return moves[o], true
			}
			if rest, ok := cutPrefixFold(p, o+`\`); ok {
				return filepath.Join(moves[o], rest), true
			}
		}
		return "", false
	}
	seen := map[string]bool{}
	links, ok, elsewhere := 0, 0, 0
	var broken []string
	for _, line := range before {
		for _, p := range line {
			p = filepath.Clean(strings.TrimPrefix(strings.TrimRight(p, `.,;:'。，；：）)]`), `\\?\`))
			if seen[strings.ToLower(p)] || !fileExists(p) {
				continue
			}
			seen[strings.ToLower(p)] = true
			nw, moved := newPlace(p)
			if !moved {
				elsewhere++
				continue
			}
			links++
			if fileExists(nw) {
				ok++
			} else {
				broken = append(broken, p+" -> "+nw)
			}
		}
	}
	// Nothing in the new transcript may still lead into a moved folder or
	// the old user folder, wherever it ends like a path.
	stale := 0
	for _, line := range after {
		for _, p := range line {
			p = strings.TrimPrefix(p, `\\?\`)
			for _, o := range append(append([]string{}, olds...), oldHome) {
				if strings.EqualFold(o, newHome) {
					continue
				}
				if rest, hit := cutPrefixFold(p, o); hit && (rest == "" || pathEndsAt([]byte(rest)) || rest[0] == '\\') {
					stale++
					if stale <= 3 {
						t.Logf("%s: still points at the old place: %s", name, p)
					}
					break
				}
			}
		}
	}
	t.Logf("%s: %d lines; %d files and folders of moved projects linked: %d open on the new machine, %d broken; %d paths elsewhere on disk (not part of the conversation's folders); %d left pointing at the old place",
		name, len(after), links, ok, len(broken), elsewhere, stale)
	for i, b := range broken {
		if i < 5 {
			t.Errorf("%s: broken link %s", name, b)
		}
	}
	if stale > 0 {
		t.Errorf("%s: %d links still point at the old machine", name, stale)
	}
}

func folderSize(dir string) int64 {
	if dir == "" || broadFolder(dir) || !dirExists(dir) {
		return 0
	}
	files := map[string]localFile{}
	addTree(files, dir, "")
	var n int64
	for _, f := range files {
		n += f.size
	}
	return n
}

func filesIn(dir string) int {
	files := map[string]localFile{}
	addTree(files, strings.TrimPrefix(dir, `\\?\`), "")
	return len(files)
}

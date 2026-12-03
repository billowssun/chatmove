package core

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// The Claude desktop app keeps one metadata file per conversation
// (local_<app id>.json, holding the transcript's cliSessionId) and leaves a
// deleted_<id> marker when a conversation is removed. The transcript itself
// can outlive the removal, so exports consult this list to leave removed
// conversations behind.

type claudeSessionMeta struct {
	Cwd      string
	Archived bool
	File     string // the local_*.json file
	Rel      string // <account>/<organization> it sits under
	Title    string
	Updated  int64 // last activity, unix ms
}

type claudeAppState struct {
	hasApp  bool
	live    map[string]claudeSessionMeta // by cliSessionId
	deleted map[string]bool              // app ids and cliSessionIds
}

// claudeMetaRoots lists where desktop builds keep claude-code-sessions: the
// regular installer under %APPDATA%\Claude, the Microsoft Store build under
// %LOCALAPPDATA%\Claude-Data\<package>.
func claudeMetaRoots() []string {
	var roots []string
	if a := os.Getenv("APPDATA"); a != "" {
		roots = append(roots, filepath.Join(a, "Claude", "claude-code-sessions"))
	}
	if l := os.Getenv("LOCALAPPDATA"); l != "" {
		m, _ := filepath.Glob(filepath.Join(l, "Claude-Data", "*", "claude-code-sessions"))
		roots = append(roots, m...)
	}
	return roots
}

func loadClaudeApp() claudeAppState {
	st := claudeAppState{live: map[string]claudeSessionMeta{}, deleted: map[string]bool{}}
	for _, root := range claudeMetaRoots() {
		// <root>/<account>/<organization>/{local_*.json, deleted_*}
		files, _ := filepath.Glob(filepath.Join(root, "*", "*", "*"))
		for _, f := range files {
			name := filepath.Base(f)
			switch {
			case strings.HasPrefix(name, "deleted_"):
				st.deleted[strings.TrimPrefix(name, "deleted_")] = true
			case strings.HasPrefix(name, "local_") && strings.HasSuffix(name, ".json"):
				b, err := os.ReadFile(f)
				if err != nil {
					continue
				}
				var m struct {
					CliSessionID   string  `json:"cliSessionId"`
					Cwd            string  `json:"cwd"`
					IsArchived     bool    `json:"isArchived"`
					Title          string  `json:"title"`
					LastActivityAt float64 `json:"lastActivityAt"`
				}
				if json.Unmarshal(b, &m) != nil || m.CliSessionID == "" {
					continue
				}
				st.hasApp = true
				rel, _ := filepath.Rel(root, filepath.Dir(f))
				st.live[m.CliSessionID] = claudeSessionMeta{Cwd: m.Cwd, Archived: m.IsArchived, File: f, Rel: filepath.ToSlash(rel),
					Title: m.Title, Updated: int64(m.LastActivityAt)}
			}
		}
	}
	return st
}

// removed reports whether the user took this conversation out of the app's
// list: deleted, archived, or (when the desktop app is in use at all) no
// longer listed. Without the desktop app every transcript counts as live.
func (s claudeAppState) removed(sid string) bool {
	if s.deleted[sid] {
		return true
	}
	if !s.hasApp {
		return false
	}
	m, ok := s.live[sid]
	return !ok || m.Archived
}

var uuidRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

// claudeSplit breaks claude/projects/<project>/<rest> into its parts.
func claudeSplit(rel string) (project, rest string, ok bool) {
	r, found := strings.CutPrefix(rel, "claude/projects/")
	if !found {
		return "", "", false
	}
	project, rest, ok = strings.Cut(r, "/")
	return
}

// claudeSessionOf returns the conversation a file under a project belongs
// to: <uuid>.jsonl, the <uuid>/ folder beside it (titles, sub-agents, tool
// output) and <uuid>.desktop-released.json. Project-wide files such as
// memory/*.md return "".
func claudeSessionOf(rel string) string {
	_, rest, ok := claudeSplit(rel)
	if !ok {
		return ""
	}
	first, _, _ := strings.Cut(rest, "/")
	return uuidRe.FindString(first)
}

var cwdRe = regexp.MustCompile(`"cwd":"((?:[^"\\]|\\.)*)"`)

// firstCwd finds the first "cwd" value in a transcript, reading at most the
// first 32 MB (lines carrying screenshots can be several MB each).
func firstCwd(r interface{ Read([]byte) (int, error) }) string {
	buf := make([]byte, 0, 1<<20)
	chunk := make([]byte, 1<<20)
	for len(buf) < 32<<20 {
		n, err := r.Read(chunk)
		buf = append(buf, chunk[:n]...)
		if m := cwdRe.FindSubmatch(buf); m != nil {
			var s string
			if json.Unmarshal(append(append([]byte{'"'}, m[1]...), '"'), &s) == nil {
				return s
			}
		}
		if err != nil {
			break
		}
	}
	return ""
}

const claudeMetaPrefix = "claude/app-sessions/"

// claudeMetaImport is one desktop-app metadata file from a pack, with the
// working folder it should point at on this machine.
type claudeMetaImport struct {
	rel string         // <account>/<organization> on the old machine
	obj map[string]any // the original local_*.json
	sid string         // cliSessionId
	cwd string         // working folder on this machine
	rw  *lineRewriter  // old paths -> new ones, for the other path fields
}

// errClaudeNoList means the desktop app is installed but the signed-in
// account has no conversation list folder yet.
var errClaudeNoList = errors.New("Claude 桌面版里当前登录的账号还没有对话列表：请先打开 Claude，登录后进入 Code 页面一次，然后再导入同一个压缩包（已导入的不会重复）")

// claudeActiveDir finds the folder the desktop app reads its conversation
// list from right now: <root>/<signed-in account>/<organization>.
//
// The app only shows the list of the account it is signed in to, and the new
// machine is often signed in to a different account than the old one, so the
// pack's own <account>/<organization> cannot be trusted. The signed-in
// account is the lastKnownAccountUuid in the app's config.json next to the
// list; among its organizations (and across installs, when both the
// installer and the Store build are present) the one used most recently wins.
func claudeActiveDir(oldRel string) string {
	type cand struct {
		dir    string
		known  bool  // under the signed-in account
		latest int64 // newest list entry inside, or the folder's own time
	}
	_, oldOrg, _ := strings.Cut(oldRel, "/")
	var cands []cand
	signedIn := false
	for _, root := range claudeMetaRoots() {
		if !dirExists(root) {
			continue
		}
		var cfg struct {
			Account string `json:"lastKnownAccountUuid"`
		}
		if b, err := os.ReadFile(filepath.Join(filepath.Dir(root), "config.json")); err == nil {
			json.Unmarshal(b, &cfg)
		}
		signedIn = signedIn || cfg.Account != ""
		orgs, _ := filepath.Glob(filepath.Join(root, "*", "*"))
		for _, d := range orgs {
			if !dirExists(d) {
				continue
			}
			c := cand{dir: d, known: cfg.Account != "" && strings.EqualFold(filepath.Base(filepath.Dir(d)), cfg.Account)}
			if info, err := os.Stat(d); err == nil {
				c.latest = info.ModTime().UnixNano()
			}
			files, _ := filepath.Glob(filepath.Join(d, "local_*.json"))
			for _, f := range files {
				if info, err := os.Stat(f); err == nil && info.ModTime().UnixNano() > c.latest {
					c.latest = info.ModTime().UnixNano()
				}
			}
			cands = append(cands, c)
		}
	}
	best := -1
	for i, c := range cands {
		if best < 0 {
			best = i
			continue
		}
		b := cands[best]
		switch {
		case c.known != b.known:
			if c.known {
				best = i
			}
		case c.latest != b.latest:
			if c.latest > b.latest {
				best = i
			}
		case filepath.Base(c.dir) == oldOrg: // same organization as before
			best = i
		}
	}
	if best < 0 || (signedIn && !cands[best].known) {
		return "" // the signed-in account has no list folder yet
	}
	return cands[best].dir
}

// Fields of a list entry that only make sense on the machine and in the app
// session that wrote them: an open turn, a browser tab, a remote-control
// bridge, crash marks. Carried over they can make the app treat an imported
// conversation as still running or broken.
var claudeRuntimeKeys = []string{
	"turnOpenAt", "chromeTabGroupId", "bridgeSessionIds", "remoteControlUserEnabled",
	"steeredByRemoteClient", "interruptedAwaitingPerson", "priorErrorMark", "queryCrashes",
	"pendingSystemReminder", "terminalClaudeTabOrdinal",
}

// writeClaudeMeta adds the desktop app's list entries for imported
// conversations to the list the app shows now. It skips conversations
// already in that list or deleted here, and returns how many it wrote.
func writeClaudeMeta(metas []claudeMetaImport, local claudeAppState) (int, error) {
	if len(metas) == 0 {
		return 0, nil
	}
	installed := false
	for _, r := range claudeMetaRoots() {
		if dirExists(filepath.Dir(r)) {
			installed = true
		}
	}
	if !installed {
		return 0, nil // no desktop app here; the CLI finds transcripts on its own
	}
	dir := claudeActiveDir(metas[0].rel)
	if dir == "" {
		return 0, errClaudeNoList
	}
	// What this list already holds: an entry kept under another account does
	// not count, the app would not show it.
	listed := map[string]bool{}
	files, _ := filepath.Glob(filepath.Join(dir, "local_*.json"))
	for _, f := range files {
		var m struct {
			CliSessionID string `json:"cliSessionId"`
		}
		if b, err := os.ReadFile(f); err == nil && json.Unmarshal(b, &m) == nil {
			listed[m.CliSessionID] = true
		}
	}
	written := 0
	for _, m := range metas {
		if listed[m.sid] || local.deleted[m.sid] {
			continue
		}
		id := str(m.obj["sessionId"])
		if !strings.HasPrefix(id, "local_") || local.deleted[strings.TrimPrefix(id, "local_")] {
			continue
		}
		dst := filepath.Join(dir, id+".json")
		if _, err := os.Stat(dst); err == nil {
			continue
		}
		b, err := claudeMetaFor(m)
		if err != nil {
			return written, err
		}
		if err := os.MkdirAll(dir, 0755); err != nil {
			return written, err
		}
		if err := writeAtomic(dst, b); err != nil {
			return written, err
		}
		listed[m.sid] = true
		written++
	}
	return written, nil
}

// claudeMetaFor rewrites a packed list entry for this machine: every old
// path in it (project folder, shell folders, git anchors, recent folders ...)
// now points at the new place, and runtime-only fields are dropped.
func claudeMetaFor(m claudeMetaImport) ([]byte, error) {
	b, err := json.Marshal(m.obj)
	if err != nil {
		return nil, err
	}
	if !m.rw.empty() {
		obj := map[string]any{}
		if json.Unmarshal(m.rw.line(b), &obj) == nil {
			m.obj = obj
		}
	}
	for _, k := range []string{"cwd", "originCwd", "gitAnchorsFolderRealpath"} {
		if _, ok := m.obj[k]; ok || k == "cwd" {
			m.obj[k] = m.cwd
		}
	}
	if fp, ok := m.obj["folderPlace"].(map[string]any); ok {
		fp["cwd"], fp["realPath"] = m.cwd, m.cwd
	}
	for _, k := range claudeRuntimeKeys {
		delete(m.obj, k)
	}
	return json.Marshal(m.obj)
}

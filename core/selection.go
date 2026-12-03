package core

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"
)

// Before exporting, the user sees the conversations the app lists and ticks
// the ones to take along. Export then packs only those, with everything they
// need: transcript, list entry, working folder and files they wrote.

// Conversation is one row of the export picker.
type Conversation struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Mode    string `json:"mode"`    // the app mode it was made in, as the app names it
	Group   string `json:"group"`   // the project it belongs to, or "无项目对话"
	Folder  string `json:"folder"`  // its working folder
	Updated int64  `json:"updated"` // last activity, unix ms
}

const noProjectGroup = "无项目对话"

// ListConversations lists what the app's own sidebar shows, newest first.
func ListConversations(app App, p Paths) ([]Conversation, error) {
	var out []Conversation
	if app == AppCodex {
		vis, ok := codexSidebar(p.CodexDir)
		if !ok {
			return nil, nil
		}
		for id, pl := range vis.places {
			c := Conversation{ID: id, Title: oneLine(vis.title[id]), Folder: vis.cwd[id], Updated: vis.recent[id], Group: pl.Project, Mode: "Codex"}
			if vis.work[id] {
				c.Mode = "Work"
			}
			if pl.Kind != "project" || c.Group == "" {
				c.Group = noProjectGroup
			}
			out = append(out, c)
		}
	} else {
		files, err := newMapper(p.config(app)).scan()
		if err != nil {
			return nil, err
		}
		st := loadClaudeApp()
		dropRemoved(files, st)
		cwds := claudeProjectCwds(files, st)
		// A conversation saved under two project folders (after an earlier
		// move) is one row: its longest copy.
		best := map[string]string{}
		for rel, f := range files {
			if sid := sessionID(app, rel); sid != "" && (best[sid] == "" || f.size > files[best[sid]].size) {
				best[sid] = rel
			}
		}
		for sid, rel := range best {
			f := files[rel]
			proj, _, _ := claudeSplit(rel)
			c := Conversation{ID: sid, Folder: cwds[proj], Updated: f.mtime / 1e6, Mode: "Code"}
			if m, ok := st.live[sid]; ok {
				c.Title, c.Updated = m.Title, max(m.Updated, c.Updated)
				if m.Cwd != "" {
					c.Folder = m.Cwd
				}
			}
			if c.Title == "" {
				c.Title = claudeTranscriptTitle(f.abs)
			}
			c.Title = oneLine(c.Title)
			c.Group = filepath.Base(c.Folder)
			if c.Folder == "" || broadFolder(c.Folder) || strings.Contains(strings.ToLower(c.Folder), `\scratch-workspaces\`) {
				c.Group = noProjectGroup // a chat started without picking a folder
			}
			out = append(out, c)
		}
	}
	for i := range out {
		out[i].Folder = strings.TrimPrefix(out[i].Folder, `\\?\`)
		if out[i].Title == "" {
			out[i].Title = "（未命名对话）"
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Updated > out[j].Updated })
	return out, nil
}

// claudeTranscriptTitle names a conversation the desktop app does not list
// (used from the terminal only): its saved title, else its first prompt.
func claudeTranscriptTitle(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	br := bufio.NewReaderSize(f, 1<<20)
	first := ""
	for n := 0; n < 4000; n++ {
		line, err := br.ReadBytes('\n')
		var v struct {
			Type        string `json:"type"`
			CustomTitle string `json:"customTitle"`
			Summary     string `json:"summary"`
			IsMeta      bool   `json:"isMeta"`
			Message     struct {
				Content any `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(line, &v) == nil {
			switch {
			case v.CustomTitle != "":
				return v.CustomTitle
			case v.Type == "summary" && v.Summary != "":
				return v.Summary
			case v.Type == "user" && !v.IsMeta && first == "":
				first = userText(v.Message.Content)
			}
		}
		if err != nil {
			break
		}
	}
	return first
}

// userText is the typed text of a user message, not tool results or
// command wrappers.
func userText(c any) string {
	switch t := c.(type) {
	case string:
		if strings.HasPrefix(t, "<") {
			return ""
		}
		return t
	case []any:
		for _, x := range t {
			if m, ok := x.(map[string]any); ok && str(m["type"]) == "text" {
				if s := userText(str(m["text"])); s != "" {
					return s
				}
			}
		}
	}
	return ""
}

func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) > 80 {
		s = string([]rune(s)[:80]) + "…"
	}
	return s
}

// selectClaude keeps the chosen conversations in a file listing, and the
// project-wide files (memory notes) of their projects only.
func selectClaude(files map[string]localFile, chosen map[string]bool) {
	projects := map[string]bool{}
	for rel := range files {
		if sid := claudeSessionOf(rel); sid != "" && chosen[sid] {
			proj, _, _ := claudeSplit(rel)
			projects[proj] = true
		}
	}
	for rel := range files {
		proj, _, ok := claudeSplit(rel)
		if !ok {
			continue
		}
		if sid := claudeSessionOf(rel); sid != "" && !chosen[sid] || sid == "" && !projects[proj] {
			delete(files, rel)
		}
	}
}

// selectCodex narrows the sidebar to the chosen threads and their
// sub-agents.
func selectCodex(vis *codexVisible, chosen map[string]bool) {
	for id := range vis.keep {
		if !chosen[id] && !chosen[vis.top[id]] {
			delete(vis.keep, id)
			delete(vis.places, id)
		}
	}
}

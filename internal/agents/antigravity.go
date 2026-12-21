package agents

import (
	"bytes"
	"cmp"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// All knowledge of the Antigravity CLI's files and its server lives in this file. Each `agy` holds a
// lock per open conversation and runs a server on 127.0.0.1 that knows what they do.

// The Antigravity mark, from lobe-icons (MIT).
//
//go:embed antigravity.svg
var agyIcon string

func init() {
	add(AgentType{
		Name:     "antigravity",
		Label:    "Antigravity",
		Icon:     strings.TrimSpace(agyIcon),
		Color:    "#4285f4",
		Sessions: agySessions,
	})
}

const (
	agyTimeout  = 500 * time.Millisecond // per request
	maxAgyReply = 16 << 20
	agyPageSize = 100
	maxAgyPages = 100
)

// agyServer is a discovery file: where the server of one `agy` listens and the token it wants.
type agyServer struct {
	PID       int    `json:"pid"`
	HTTPPort  int    `json:"httpPort"`
	CSRFToken string `json:"csrfToken"`
}

type agyConversation struct {
	ID          string `json:"id"`
	Annotations struct {
		Title string `json:"title"`
	} `json:"annotations"`
	State struct {
		Summary    string    `json:"summary"`
		RunState   string    `json:"runState"`
		UpdateTime time.Time `json:"updateTime"` // zero before the first step
	} `json:"state"`
}

func (c agyConversation) busy() bool {
	return c.State.RunState == "RUN_STATE_RUNNING" || c.State.RunState == "RUN_STATE_CANCELLING"
}

// newer reports whether c says more than old, the same conversation from another server. Only the
// server that runs a conversation reports it as running.
func (c agyConversation) newer(old agyConversation) bool {
	if c.busy() != old.busy() {
		return c.busy()
	}
	return c.State.UpdateTime.After(old.State.UpdateTime)
}

// agyHistory is the folder of each conversation the user typed in, from history.jsonl, between scans.
type agyHistory struct {
	size    int64
	mtime   time.Time
	folders map[string]string
}

func agySessions(env *Env) ([]Session, error) {
	dir, ok := env.folder("", filepath.Join(".gemini", "antigravity-cli"))
	if !ok {
		return nil, nil
	}
	// First, as the presence folder keeps a file for every conversation ever opened.
	servers, serverErr := runningAgyServers(env, filepath.Join(dir, "daemon"))
	if len(servers) == 0 && serverErr == nil {
		return nil, nil
	}
	open, err := openAgyConversations(filepath.Join(dir, "presence"))
	if err != nil {
		return nil, fmt.Errorf("cannot tell which Antigravity conversations are open: %w", err)
	}
	if len(open) == 0 {
		return nil, nil
	}
	history := state(env, "antigravity", func() *agyHistory { return &agyHistory{} })
	if err := history.read(filepath.Join(dir, "history.jsonl")); err != nil {
		return nil, fmt.Errorf("cannot read the Antigravity history: %w", err)
	}
	// Headless runs and sub-agents hold a lock too, but the user never typed in them.
	open = slices.DeleteFunc(open, func(id string) bool { return history.folders[id] == "" })
	if len(open) == 0 {
		return nil, nil
	}
	if len(servers) == 0 {
		return nil, serverErr
	}
	found, err := askAgyServers(servers, open)
	if err != nil || found == nil {
		return nil, err
	}
	var sessions []Session
	for _, id := range open {
		c := found[id]
		last := c.State.UpdateTime
		switch {
		case c.busy():
			last = time.Now()
		case last.IsZero():
			last = modTime(filepath.Join(dir, "presence", id+".lock"))
		}
		name := cmp.Or(c.Annotations.Title, c.State.Summary, id[:min(8, len(id))])
		sessions = append(sessions, Session{Name: name, Cwd: history.folders[id], Busy: c.busy(), Last: last})
	}
	return sessions, nil
}

// openAgyConversations returns the ids of the conversations a process has open now.
func openAgyConversations(presence string) ([]string, error) {
	des, err := os.ReadDir(presence)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	held, err := lockCheck()
	if err != nil {
		return nil, err
	}
	var open []string
	for _, de := range des {
		id, ok := strings.CutSuffix(de.Name(), ".lock")
		if !ok {
			continue
		}
		h, err := held(filepath.Join(presence, de.Name()))
		if err != nil {
			return nil, err
		}
		if h {
			open = append(open, id)
		}
	}
	return open, nil
}

func (h *agyHistory) read(path string) error {
	st, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		*h = agyHistory{}
		return nil
	}
	if err != nil {
		return err
	}
	if h.folders != nil && st.Size() == h.size && st.ModTime().Equal(h.mtime) {
		return nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	folders := map[string]string{}
	parsed := false
	for line := range bytes.Lines(b) {
		var e struct {
			ConversationID string `json:"conversationId"` // none before the conversation exists
			Workspace      string `json:"workspace"`
		}
		if json.Unmarshal(line, &e) != nil || e.Workspace == "" {
			continue
		}
		parsed = true
		if e.ConversationID != "" {
			folders[e.ConversationID] = e.Workspace
		}
	}
	if !parsed && len(bytes.TrimSpace(b)) > 0 {
		return fmt.Errorf("no line of %s names a folder", path)
	}
	*h = agyHistory{st.Size(), st.ModTime(), folders}
	return nil
}

// runningAgyServers returns the server of each running agy, and an error for a discovery file it
// cannot read.
func runningAgyServers(env *Env, daemon string) (servers []agyServer, err error) {
	des, err := os.ReadDir(daemon)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("cannot find the Antigravity servers: %w", err)
	}
	for _, de := range des {
		if ok, _ := filepath.Match("cli_*.json", de.Name()); !ok {
			continue
		}
		path := filepath.Join(daemon, de.Name())
		s, readErr := readAgyServer(path)
		switch {
		case errors.Is(readErr, fs.ErrNotExist):
		case readErr != nil:
			err = readErr
		case env.running(s.PID, modTime(path).UnixMilli()):
			servers = append(servers, s)
		}
	}
	return servers, err
}

// askAgyServers returns what the servers know about the conversations in open, by id. It returns
// nil when every server refuses the connection: agy is exiting.
func askAgyServers(servers []agyServer, open []string) (map[string]agyConversation, error) {
	var found map[string]agyConversation
	for _, s := range servers {
		cs, err := s.conversations(open)
		if errors.Is(err, errConnRefused) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("cannot list the Antigravity conversations: %w", err)
		}
		if found == nil {
			found = map[string]agyConversation{}
		}
		for id, c := range cs {
			if old, ok := found[id]; !ok || c.newer(old) {
				found[id] = c
			}
		}
	}
	return found, nil
}

func readAgyServer(path string) (agyServer, error) {
	var s agyServer
	b, err := os.ReadFile(path)
	if err != nil {
		return s, err
	}
	// The JSON error is left out, as it can quote the token.
	if json.Unmarshal(b, &s) != nil || s.PID <= 0 || s.HTTPPort <= 0 || s.CSRFToken == "" {
		return s, fmt.Errorf("cannot read %s: want a pid, a port and a token", path)
	}
	return s, nil
}

// conversations returns those of the ids in open that the server lists. This is the only request
// kijk makes: the same server can create and delete conversations.
func (s agyServer) conversations(open []string) (map[string]agyConversation, error) {
	found := map[string]agyConversation{}
	pageToken := ""
	for range maxAgyPages {
		page, next, err := s.listConversations(pageToken)
		if err != nil {
			return nil, err
		}
		for _, c := range page {
			if slices.Contains(open, c.ID) {
				found[c.ID] = c
			}
		}
		if len(found) == len(open) || next == "" {
			break
		}
		pageToken = next
	}
	return found, nil
}

// agyClient sends the token to the server on this machine only: no proxy, and no redirect.
var agyClient = &http.Client{
	Timeout:       agyTimeout,
	Transport:     &http.Transport{DisableKeepAlives: true},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func (s agyServer) listConversations(pageToken string) (page []agyConversation, next string, err error) {
	params := map[string]any{"pageSize": agyPageSize, "includeArchived": true}
	if pageToken != "" {
		params["pageToken"] = pageToken
	}
	body, _ := json.Marshal(params)
	req, err := http.NewRequest("POST", fmt.Sprintf("http://127.0.0.1:%d/product.v1.ConversationService/ListConversations", s.HTTPPort), bytes.NewReader(body))
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Connect-Protocol-Version", "1")
	req.Header.Set("X-Antigravity-Csrf-Token", s.CSRFToken)
	res, err := agyClient.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("the server on port %d answered with status %d", s.HTTPPort, res.StatusCode)
	}
	var reply struct {
		Conversations []agyConversation `json:"conversations"`
		NextPageToken string            `json:"nextPageToken"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, maxAgyReply)).Decode(&reply); err != nil {
		return nil, "", fmt.Errorf("unreadable reply of the server on port %d: %w", s.HTTPPort, err)
	}
	if slices.ContainsFunc(reply.Conversations, func(c agyConversation) bool { return c.ID == "" }) {
		return nil, "", fmt.Errorf("unreadable reply of the server on port %d: a conversation without an id", s.HTTPPort)
	}
	return reply.Conversations, reply.NextPageToken, nil
}

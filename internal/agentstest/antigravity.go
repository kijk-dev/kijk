package agentstest

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"
)

// FakeAgy is a running Antigravity CLI for tests: its server, its discovery file, and the locks of
// the conversations it has open. It records each request.
type FakeAgy struct {
	Token string
	File  string // its discovery file
	t     *testing.T
	dir   string
	mu    sync.Mutex
	list  []AgyConversation
	reqs  []AgyRequest
	reply http.HandlerFunc
}

// AgyConversation is a conversation the server lists. Title, Summary and Updated may be left out.
type AgyConversation struct {
	ID, Title, Summary string
	State              string // such as "RUNNING"
	Updated            time.Time
}

// AgyRequest is one request the fake got.
type AgyRequest struct {
	Path   string
	Header http.Header
	Body   map[string]any
}

// Only a running agy lists its conversations, so a fake one serves the agent.
func init() {
	starters["antigravity"] = func(t *testing.T, home, cwd, name string) {
		f := NewFakeAgy(t, home)
		f.Set(AgyConversation{ID: "c1", Title: name, State: "IDLE", Updated: time.Now()})
		f.Type("c1", cwd)
		f.Open("c1")
	}
}

// NewFakeAgy runs an agy on the machine with the home folder home.
func NewFakeAgy(t *testing.T, home string) *FakeAgy {
	t.Helper()
	f := &FakeAgy{t: t, dir: filepath.Join(home, ".gemini", "antigravity-cli")}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	port, _ := strconv.Atoi(u.Port())
	f.Token = "made-up-token-" + u.Port()
	f.File = filepath.Join(f.dir, "daemon", "cli_"+u.Port()+".json")
	f.Discover(os.Getpid(), port)
	return f
}

// Discover writes the discovery file: the recorded one, with this pid, port and token.
func (f *FakeAgy) Discover(pid, port int) {
	f.t.Helper()
	recorded, _ := filepath.Glob(filepath.Join(testdata(), "antigravity", "home", ".gemini", "antigravity-cli", "daemon", "cli_*.json"))
	if len(recorded) != 1 {
		f.t.Fatalf("recorded discovery files: %v, want one", recorded)
	}
	b, err := os.ReadFile(recorded[0])
	var disc map[string]any
	if err != nil || json.Unmarshal(b, &disc) != nil {
		f.t.Fatalf("cannot read %s: %v", recorded[0], err)
	}
	disc["pid"], disc["httpPort"], disc["csrfToken"] = pid, port, f.Token
	b, _ = json.Marshal(disc)
	f.write(f.File, b, os.O_TRUNC)
}

// Open holds the lock of a conversation, until the returned func runs or the test ends.
func (f *FakeAgy) Open(id string) (unlock func()) {
	f.t.Helper()
	path := f.Lock(id)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		f.t.Fatal(err)
	}
	unlock, err := TakeLock(path)
	if err != nil {
		f.t.Fatal(err)
	}
	unlock = sync.OnceFunc(unlock)
	f.t.Cleanup(unlock)
	return unlock
}

// Lock is the lock file of a conversation.
func (f *FakeAgy) Lock(id string) string {
	return filepath.Join(f.dir, "presence", id+".lock")
}

// Type adds what the user typed in a conversation, in the folder cwd, to the history.
func (f *FakeAgy) Type(id, cwd string) {
	f.t.Helper()
	line := map[string]any{"display": "fix the cart", "timestamp": 1797889565630, "workspace": cwd}
	if id != "" {
		line["conversationId"] = id
	}
	b, _ := json.Marshal(line)
	f.write(filepath.Join(f.dir, "history.jsonl"), append(b, '\n'), os.O_APPEND)
}

func (f *FakeAgy) write(path string, b []byte, mode int) {
	f.t.Helper()
	err := os.MkdirAll(filepath.Dir(path), 0o755)
	if err == nil {
		var out *os.File
		if out, err = os.OpenFile(path, os.O_CREATE|os.O_WRONLY|mode, 0o600); err == nil {
			defer out.Close()
			_, err = out.Write(b)
		}
	}
	if err != nil {
		f.t.Fatal(err)
	}
}

// Set gives the conversations the server lists.
func (f *FakeAgy) Set(list ...AgyConversation) {
	f.mu.Lock()
	f.list = list
	f.mu.Unlock()
}

// Play answers with the reply of a real server, from internal/agents/testdata/antigravity.
func (f *FakeAgy) Play() {
	b := readRecording("antigravity")[0].Reply
	f.Reply(func(w http.ResponseWriter, _ *http.Request) { w.Write(b) })
}

// Reply sets a handler that answers instead of the normal one.
func (f *FakeAgy) Reply(reply http.HandlerFunc) {
	f.mu.Lock()
	f.reply = reply
	f.mu.Unlock()
}

// Take gives the requests so far and forgets them.
func (f *FakeAgy) Take() []AgyRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	reqs := f.reqs
	f.reqs = nil
	return reqs
}

func (f *FakeAgy) serve(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	var body map[string]any
	json.Unmarshal(b, &body)
	f.mu.Lock()
	f.reqs = append(f.reqs, AgyRequest{r.URL.Path, r.Header, body})
	reply, list := f.reply, slices.Clone(f.list)
	f.mu.Unlock()
	switch {
	case r.Method != "POST" || r.URL.Path != "/product.v1.ConversationService/ListConversations":
		http.NotFound(w, r)
	case r.Header.Get("X-Antigravity-Csrf-Token") != f.Token:
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, `{"code":"unauthenticated","message":"unauthenticated: missing CSRF token"}`)
	case reply != nil:
		reply(w, r)
	default:
		json.NewEncoder(w).Encode(agyPage(list, body))
	}
}

// agyPage is the reply to a request for a page of list. A page token is where the page starts.
func agyPage(list []AgyConversation, body map[string]any) map[string]any {
	size, _ := body["pageSize"].(float64)
	token, _ := body["pageToken"].(string)
	from, _ := strconv.Atoi(token)
	to := min(from+int(size), len(list))
	res := map[string]any{}
	var page []any
	for _, c := range list[from:to] {
		state := map[string]any{"runState": "RUN_STATE_" + c.State}
		if c.Summary != "" {
			state["summary"] = c.Summary
		}
		if !c.Updated.IsZero() {
			state["updateTime"] = c.Updated.UTC().Format(time.RFC3339Nano)
		}
		annotations := map[string]any{}
		if c.Title != "" {
			annotations["title"] = c.Title
		}
		page = append(page, map[string]any{
			"id": c.ID, "annotations": annotations, "state": state, "futureField": map[string]any{"x": 1},
			"metadata": map[string]any{"projectId": "default-cli-project", "rootConversationId": c.ID},
		})
	}
	if page != nil {
		res["conversations"] = page
	}
	if to < len(list) {
		res["nextPageToken"] = strconv.Itoa(to)
	}
	return res
}

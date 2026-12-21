package agents

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kijk-dev/kijk/internal/agentstest"
)

type agyConv = agentstest.AgyConversation

// The agy of a real run has stopped: a fake one holds its locks and plays its recorded reply. It
// has conversation 3 closed, and 4 is a headless run.
func init() {
	live["antigravity"] = func(t *testing.T, home string) {
		recorded, _ := filepath.Glob(filepath.Join(home, ".gemini", "antigravity-cli", "daemon", "cli_*.json"))
		for _, f := range recorded {
			os.Remove(f)
		}
		f := agentstest.NewFakeAgy(t, home)
		f.Play()
		for _, n := range []int{1, 2, 4} {
			f.Open(fmt.Sprintf("11111111-0000-4000-8000-%012d", n))
		}
	}
}

func agyAgents(t *testing.T, env *Env) []Session {
	t.Helper()
	sessions, err := agySessions(env)
	if err != nil {
		t.Fatal(err)
	}
	return sessions
}

// oneAgy is a machine with one open conversation, c1 in /a.
func oneAgy(t *testing.T) (*Env, *agentstest.FakeAgy) {
	t.Helper()
	env := testEnv(t)
	f := agentstest.NewFakeAgy(t, env.Home)
	f.Set(agyConv{ID: "c1", Title: "Fix The Cart", State: "IDLE", Updated: time.Now()})
	f.Type("c1", "/a")
	f.Open("c1")
	return env, f
}

func TestAgyNotInstalled(t *testing.T) {
	env := testEnv(t)
	if got := agyAgents(t, env); len(got) != 0 || env.Installed() {
		t.Fatalf("got %+v, installed %v; want nothing", got, env.Installed())
	}
	os.MkdirAll(filepath.Join(env.Home, ".gemini", "antigravity-cli"), 0o755)
	if got := agyAgents(t, env); len(got) != 0 || !env.Installed() {
		t.Fatalf("never run: got %+v, installed %v; want no agents of an installed tool", got, env.Installed())
	}
}

func TestAgyListsOpenConversations(t *testing.T) {
	env := testEnv(t)
	f := agentstest.NewFakeAgy(t, env.Home)
	idle := time.Date(2026, 12, 21, 21, 54, 12, 0, time.UTC)
	f.Set(
		agyConv{ID: "c1", Title: "Fix The Cart", Summary: "fix the cart", State: "IDLE", Updated: idle},
		agyConv{ID: "c2", Title: "Add A Test", State: "RUNNING", Updated: idle},
		agyConv{ID: "c3", Title: "Stopping", State: "CANCELLING", Updated: idle},
		agyConv{ID: "closed", Title: "Closed", State: "IDLE", Updated: idle},
		agyConv{ID: "headless", Title: "Headless", State: "RUNNING", Updated: idle},
	)
	f.Type("", "/a")
	f.Type("c1", "/a")
	f.Type("c1", "/moved") // the last line of a conversation gives its folder
	f.Type("c2", "/b")
	f.Type("c3", "/c")
	f.Type("closed", "/d")
	f.Open("closed")()
	unlock := f.Open("c1")
	f.Open("c2")
	f.Open("c3")
	f.Open("headless")

	got := agyAgents(t, env)
	if len(got) != 3 {
		t.Fatalf("got %+v, want c1, c2 and c3", got)
	}
	if g := got[0]; g.Name != "Fix The Cart" || g.Cwd != "/moved" || g.Busy || !g.Last.Equal(idle) {
		t.Errorf("idle agent = %+v, want its last activity at %v", g, idle)
	}
	for i, want := range []Session{{Name: "Add A Test", Cwd: "/b"}, {Name: "Stopping", Cwd: "/c"}} {
		if g := got[i+1]; g.Name != want.Name || g.Cwd != want.Cwd || !g.Busy || time.Since(g.Last) > time.Minute {
			t.Errorf("got %+v, want %s in %s, Busy now", g, want.Name, want.Cwd)
		}
	}

	unlock()
	f.Type("headless", "/e") // the user goes on with it in a terminal
	got = agyAgents(t, env)
	if len(got) != 3 || got[0].Name != "Add A Test" || got[2].Cwd != "/e" {
		t.Errorf("got %+v, want c1 gone and the one typed in now", got)
	}
}

func TestAgyName(t *testing.T) {
	env := testEnv(t)
	f := agentstest.NewFakeAgy(t, env.Home)
	f.Set(
		agyConv{ID: "a-summary", Summary: "fix the cart", State: "IDLE", Updated: time.Now()},
		agyConv{ID: "b2345678-no-step-yet", State: "IDLE"},
	)
	for _, id := range []string{"a-summary", "b2345678-no-step-yet", "c-new"} {
		f.Type(id, "/a")
		f.Open(id)
	}
	opened := time.Date(2026, 12, 21, 21, 0, 0, 0, time.UTC)
	os.Chtimes(f.Lock("b2345678-no-step-yet"), opened, opened)
	got := agyAgents(t, env)
	if len(got) != 3 || got[0].Name != "fix the cart" || got[1].Name != "b2345678" || got[2].Name != "c-new" {
		t.Fatalf("got %+v, want the summary, else the start of the id", got)
	}
	if !got[1].Last.Equal(opened) || got[1].Busy {
		t.Errorf("no step yet: %+v, want Idle since it was opened, %v", got[1], opened)
	}
}

// Every server lists every stored conversation, but only the one that runs it says RUNNING.
func TestAgyTwoServers(t *testing.T) {
	env := testEnv(t)
	now := time.Now()
	a, b := agentstest.NewFakeAgy(t, env.Home), agentstest.NewFakeAgy(t, env.Home)
	for _, id := range []string{"c1", "c2", "c3"} {
		a.Type(id, "/a")
	}
	a.Open("c1")
	b.Open("c2")
	b.Open("c3")
	conv := func(id, state string, age time.Duration) agyConv {
		return agyConv{ID: id, Title: id, State: state, Updated: now.Add(-age)}
	}
	a.Set(conv("c1", "RUNNING", time.Hour), conv("c2", "IDLE", 0), conv("c3", "IDLE", time.Hour))
	b.Set(conv("c1", "IDLE", 0), conv("c2", "RUNNING", time.Hour), conv("c3", "IDLE", time.Minute))
	got := agyAgents(t, env)
	if len(got) != 3 || !got[0].Busy || !got[1].Busy {
		t.Fatalf("got %+v, want c1 and c2 Busy", got)
	}
	if got[2].Busy || !got[2].Last.Equal(now.Add(-time.Minute)) {
		t.Errorf("c3 = %+v, want Idle since its newest update", got[2])
	}
}

func TestAgyRequest(t *testing.T) {
	env := testEnv(t)
	f := agentstest.NewFakeAgy(t, env.Home)
	f.Type("c1", "/a")
	f.Open("c1")()
	f.Open("headless")
	if got := agyAgents(t, env); len(got) != 0 || len(f.Take()) != 0 {
		t.Fatalf("got %+v; want no agents and no request while the user has nothing open", got)
	}

	var list []agyConv
	for i := range 250 {
		list = append(list, agyConv{ID: fmt.Sprint("stored", i), Title: "Stored", State: "IDLE", Updated: time.Now()})
	}
	list[120] = agyConv{ID: "c1", Title: "On The Second Page", State: "RUNNING", Updated: time.Now()}
	f.Set(list...)
	f.Open("c1")
	if got := agyAgents(t, env); len(got) != 1 || got[0].Name != "On The Second Page" || !got[0].Busy {
		t.Fatalf("got %+v, want the conversation of the second page", got)
	}
	reqs := f.Take()
	if len(reqs) != 2 {
		t.Fatalf("%d requests, want two pages and no third", len(reqs))
	}
	for _, r := range reqs {
		if r.Path != "/product.v1.ConversationService/ListConversations" || r.Header.Get("Connect-Protocol-Version") != "1" ||
			r.Header.Get("Content-Type") != "application/json" || r.Body["includeArchived"] != true {
			t.Errorf("request = %+v", r)
		}
	}
}

// agy is exiting, or left its files behind in a crash: no agents, and no error.
func TestAgyServerGone(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closed := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	for name, gone := range map[string]func(f *agentstest.FakeAgy){
		"no discovery file":  func(f *agentstest.FakeAgy) { os.Remove(f.File) },
		"no daemon folder":   func(f *agentstest.FakeAgy) { os.RemoveAll(filepath.Dir(f.File)) },
		"connection refused": func(f *agentstest.FakeAgy) { f.Discover(os.Getpid(), closed) },
		"dead process":       func(f *agentstest.FakeAgy) { f.Discover(deadPID(t), closed) },
		"reused pid": func(f *agentstest.FakeAgy) {
			old := time.Now().Add(-24 * time.Hour)
			os.Chtimes(f.File, old, old)
		},
	} {
		t.Run(name, func(t *testing.T) {
			env, f := oneAgy(t)
			gone(f)
			if got := agyAgents(t, env); len(got) != 0 {
				t.Errorf("got %+v, want no agents", got)
			}
			if len(f.Take()) != 0 {
				t.Error("kijk asked a server that is gone")
			}
		})
	}
}

func TestAgyStaleDiscoveryFiles(t *testing.T) {
	env, f := oneAgy(t)
	daemon := filepath.Dir(f.File)
	write(t, filepath.Join(daemon, "cli_1.json"), "{broken")
	write(t, filepath.Join(daemon, "cli_2.json"), fmt.Sprintf(`{"pid":%d,"httpPort":1,"csrfToken":"x"}`, deadPID(t)))
	write(t, filepath.Join(daemon, "cli-server.json"), "not a discovery file")
	if got := agyAgents(t, env); len(got) != 1 || got[0].Name != "Fix The Cart" {
		t.Fatalf("got %+v, want the agent of the server that works", got)
	}
}

func TestAgyErrors(t *testing.T) {
	answer := func(status int, body string) func(*testing.T, *Env, *agentstest.FakeAgy) {
		return func(_ *testing.T, _ *Env, f *agentstest.FakeAgy) {
			f.Reply(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(status)
				fmt.Fprint(w, strings.ReplaceAll(body, "TOKEN", f.Token))
			})
		}
	}
	for name, breaks := range map[string]func(*testing.T, *Env, *agentstest.FakeAgy){
		"unauthenticated": answer(401, `{"code":"unauthenticated","message":"bad token TOKEN"}`),
		"server error":    answer(500, "TOKEN"),
		"not json":        answer(200, "TOKEN"),
		"wrong shape":     answer(200, `{"conversations":"TOKEN"}`),
		"no id":           answer(200, `{"conversations":[{"name":"c1"}]}`),
		"cut off":         answer(200, `{"conversations":[{"id":"c1"`),
		"too large":       answer(200, `{"conversations":[`+strings.Repeat(" ", maxAgyReply)+`]}`),
		"hangs": func(_ *testing.T, _ *Env, f *agentstest.FakeAgy) {
			f.Reply(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
		},
		"redirects": func(t *testing.T, _ *Env, f *agentstest.FakeAgy) {
			other := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				t.Errorf("kijk followed the redirect, with the headers %v", r.Header)
			}))
			t.Cleanup(other.Close)
			f.Reply(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
			})
		},
		"another server works": func(t *testing.T, env *Env, f *agentstest.FakeAgy) {
			agentstest.NewFakeAgy(t, env.Home).Set(agyConv{ID: "c1", State: "IDLE"})
			answer(500, "")(t, env, f)
		},
		"broken discovery file": func(t *testing.T, _ *Env, f *agentstest.FakeAgy) {
			write(t, f.File, `{"pid":1,"httpPort":1,"csrfToken":`+f.Token)
		},
		"discovery file without a port": func(t *testing.T, _ *Env, f *agentstest.FakeAgy) {
			write(t, f.File, `{"pid":1,"csrfToken":"`+f.Token+`"}`)
		},
		"unreadable history": func(t *testing.T, env *Env, _ *agentstest.FakeAgy) {
			write(t, filepath.Join(env.Home, ".gemini", "antigravity-cli", "history.jsonl"), "{broken\n{\"future\":1}\n")
		},
	} {
		t.Run(name, func(t *testing.T) {
			env, f := oneAgy(t)
			breaks(t, env, f)
			start := time.Now()
			got, err := agySessions(env)
			if err == nil || got != nil {
				t.Fatalf("got %+v, %v; want an error", got, err)
			}
			if strings.Contains(err.Error(), f.Token) {
				t.Errorf("the error has the token: %v", err)
			}
			if d := time.Since(start); d > 2*agyTimeout {
				t.Errorf("took %v, want at most about %v", d, agyTimeout)
			}
		})
	}
}

// One broken line, such as one agy is still writing, hides no agent.
func TestAgyHistoryWithABrokenLine(t *testing.T) {
	env, _ := oneAgy(t)
	history := filepath.Join(env.Home, ".gemini", "antigravity-cli", "history.jsonl")
	b, _ := os.ReadFile(history)
	write(t, history, string(b)+`{"display":"fix the`)
	if got := agyAgents(t, env); len(got) != 1 || got[0].Cwd != "/a" {
		t.Fatalf("got %+v, want the agent of the line that is whole", got)
	}
}

func TestAgyScanLeavesTheLockAlone(t *testing.T) {
	env, f := oneAgy(t)
	f.Type("c2", "/b")
	f.Open("c2")()
	agyAgents(t, env)
	unlock, err := agentstest.TakeLock(f.Lock("c2"))
	if err != nil {
		t.Fatalf("agy cannot open a conversation after kijk looked: %v", err)
	}
	unlock()
}

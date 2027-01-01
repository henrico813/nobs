package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func writeNotes(t *testing.T, root string, relPaths ...string) {
	t.Helper()
	for _, rel := range relPaths {
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("note\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// Agents act on the note find returns, so a wrong pick means editing the wrong
// plan. Each case covers one rule or the order between rules.
func TestFindPicksNoteByMatchRules(t *testing.T) {
	tests := []struct {
		name        string
		notes       []string
		ref         string
		wantStatus  string
		wantPath    string
		wantMatches []string
	}{
		{
			name:       "issue code stops at word boundary",
			notes:      []string{"Projects/ABC-04 Alpha.md", "Projects/ABC-042 Beta.md"},
			ref:        "abc-04",
			wantStatus: "found",
			wantPath:   "Projects/ABC-04 Alpha.md",
		},
		{
			name:       "exact name wins over prefix",
			notes:      []string{"Plan.md", "Plan - old.md"},
			ref:        "Plan",
			wantStatus: "found",
			wantPath:   "Plan.md",
		},
		{
			name:       "exact vault path",
			notes:      []string{"A/Plan.md", "B/Plan.md"},
			ref:        "B/Plan.md",
			wantStatus: "found",
			wantPath:   "B/Plan.md",
		},
		{
			name:       "title ignores issue code and punctuation",
			notes:      []string{"Projects/ABC-113 Simplify vault: resolution.md"},
			ref:        "simplify vault resolution",
			wantStatus: "found",
			wantPath:   "Projects/ABC-113 Simplify vault: resolution.md",
		},
		{
			// Agents show ambiguous matches to the user, so the order must be stable.
			// "Plans 2/" is visited after "Plans/" but sorts before it, so this case
			// catches missing sorting.
			name:        "same title in two notes",
			notes:       []string{"Plans/ABC-113 Simplify vault.md", "Plans 2/ABC-214 Simplify vault.md"},
			ref:         "simplify vault",
			wantStatus:  "ambiguous",
			wantMatches: []string{"Plans 2/ABC-214 Simplify vault.md", "Plans/ABC-113 Simplify vault.md"},
		},
		{
			name:       "prefix skips backup notes",
			notes:      []string{"ABC-113 Plan.md", "ABC-113 Plan.backup-2026-05-18.md"},
			ref:        "ABC-113",
			wantStatus: "found",
			wantPath:   "ABC-113 Plan.md",
		},
		{
			name:       "trash notes are not found",
			notes:      []string{".trash/ABC-200 Gone.md"},
			ref:        "ABC-200",
			wantStatus: "not_found",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			t.Setenv("OBSIDIAN_VAULT_DIR", root)
			writeNotes(t, root, tt.notes...)
			want := findResponse{Status: tt.wantStatus}
			if tt.wantPath != "" {
				want.Path = filepath.Join(root, tt.wantPath)
			}
			for _, rel := range tt.wantMatches {
				want.Matches = append(want.Matches, filepath.Join(root, rel))
			}

			got, err := handleFind(findRequest{Ref: tt.ref})

			if err != nil {
				t.Fatalf("handleFind returned error: %v", err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("got %#v, want %#v", got, want)
			}
		})
	}
}

// Reads and health checks must not create files in the vault: workstation
// vaults are git repositories, the README promises these routes create no
// files, and nobs vault list calls /livez on every vault. In a read-only
// vault a write that a route depends on, such as readyHealth's write probe,
// fails, so success shows the route needs none.
func TestReadRoutesNeverWriteToVault(t *testing.T) {
	root := t.TempDir()
	t.Setenv("OBSIDIAN_VAULT_DIR", root)
	t.Setenv("NOBS_VAULT_IS_MOUNTED", "")
	writeNotes(t, root, "ABC-110 Move config.md")
	// /livez also checks that ob is installed.
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "ob"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := os.Chmod(root, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(root, 0o755) })
	if os.WriteFile(filepath.Join(root, "write-check"), nil, 0o644) == nil {
		t.Skip("read-only folders are writable for this user")
	}
	tests := []struct {
		method string
		route  string
		body   string
	}{
		{method: http.MethodPost, route: "/find", body: `{"ref":"ABC-110"}`},
		{method: http.MethodPost, route: "/search", body: `{"query":"note"}`},
		{method: http.MethodGet, route: "/livez"},
	}
	for _, tt := range tests {
		t.Run(tt.route, func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(tt.method, tt.route, strings.NewReader(tt.body))
			newBrokerMux().ServeHTTP(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
			}
		})
	}
}

// An unmounted network drive looks like an empty folder. find must report
// that, not not_found, or an agent concludes the note does not exist.
func TestFindFailsWhenVaultNotMounted(t *testing.T) {
	t.Setenv("OBSIDIAN_VAULT_DIR", t.TempDir())
	t.Setenv("NOBS_VAULT_IS_MOUNTED", "true")

	_, err := handleFind(findRequest{Ref: "ABC-110"})

	var nobsErr *NOBSError
	if !errors.As(err, &nobsErr) || nobsErr.Code != NOBSErrBrokerUnavailable {
		t.Fatalf("error = %v, want broker unavailable", err)
	}
}

// A vault folder can be a link to another folder, such as a network mount.
// find must walk the link's target and read must compare notes with the real
// folder, or find returns not_found and read rejects every note.
func TestFindWorksThroughSymlinkedVaultRoot(t *testing.T) {
	target := t.TempDir()
	writeNotes(t, target, "Projects/ABC-110 Move config.md")
	link := filepath.Join(t.TempDir(), "Vault")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OBSIDIAN_VAULT_DIR", link)

	found, err := handleFind(findRequest{Ref: "ABC-110"})
	if err != nil {
		t.Fatalf("handleFind returned error: %v", err)
	}
	read, readErr := handleRead(notePathRequest{Path: "Projects/ABC-110 Move config.md"})

	want := findResponse{Status: "found", Path: filepath.Join(link, "Projects", "ABC-110 Move config.md")}
	if !reflect.DeepEqual(found, want) {
		t.Fatalf("find = %#v, want %#v", found, want)
	}
	if readErr != nil || read.Body != "note\n" {
		t.Fatalf("read = %#v, %v", read, readErr)
	}
}

// find must wait while sync-now replaces notes, or it can report not_found for
// a note that is briefly gone.
func TestFindWaitsForSyncLock(t *testing.T) {
	root := t.TempDir()
	t.Setenv("OBSIDIAN_VAULT_DIR", root)
	writeNotes(t, root, "ABC-110 Move config.md")

	vaultMu.Lock()
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/find", strings.NewReader(`{"ref":"ABC-110"}`))
		newBrokerMux().ServeHTTP(rec, req)
		done <- rec
	}()
	select {
	case <-done:
		vaultMu.Unlock()
		t.Fatal("find answered while sync held the lock")
	case <-time.After(20 * time.Millisecond):
	}
	vaultMu.Unlock()

	select {
	case rec := <-done:
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
		}
	case <-time.After(time.Second):
		t.Fatal("find stayed blocked after the lock was released")
	}
}

// Agents call find with --json and parse status and path by name, so rejecting
// the flag or renaming a field breaks every prompt.
func TestFindCommandAcceptsJSONFlag(t *testing.T) {
	root := t.TempDir()
	t.Setenv("OBSIDIAN_VAULT_DIR", root)
	writeNotes(t, root, "ABC-110 Move config.md")
	server := httptest.NewServer(newBrokerMux())
	defer server.Close()
	t.Setenv("NOBS_BROKER_URL", server.URL)

	code, stdout := captureStdout(t, func() int { return runMain([]string{"find", "--json", "ABC-110"}) })

	if code != 0 {
		t.Fatalf("exit code = %d, output %q", code, stdout)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatalf("decode %q: %v", stdout, err)
	}
	want := map[string]any{"status": "found", "path": filepath.Join(root, "ABC-110 Move config.md")}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v, want %#v", got, want)
	}
}

func captureStdout(t *testing.T, run func() int) (int, string) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout := os.Stdout
	os.Stdout = w
	defer func() { os.Stdout = stdout }()
	output := make(chan string)
	go func() {
		b, _ := io.ReadAll(r)
		output <- string(b)
	}()
	code := run()
	w.Close()
	return code, <-output
}

// A walk must fill the index and the next find must answer from it, since
// walking a network vault for every find made each one take seconds.
func TestFindAnswersFromIndexAfterWalk(t *testing.T) {
	useEmptyIndex(t)
	root := t.TempDir()
	t.Setenv("OBSIDIAN_VAULT_DIR", root)
	writeNotes(t, root, "ABC-110 Move config.md")
	if _, err := handleFind(findRequest{Ref: "ABC-110"}); err != nil {
		t.Fatal(err)
	}
	// A walk would now pick this exact note, so getting the old one shows the index answered.
	writeNotes(t, root, "ABC-110.md")

	got, err := handleFind(findRequest{Ref: "ABC-110"})

	if err != nil {
		t.Fatal(err)
	}
	if got.Path != filepath.Join(root, "ABC-110 Move config.md") {
		t.Fatalf("find = %#v; want the indexed note", got)
	}
}

// A note moved, added or left alone by a deleted twin since the last index must
// still be found, or agents would miss notes changed on another PC.
func TestFindWalksWhenIndexIsStale(t *testing.T) {
	useEmptyIndex(t)
	root := t.TempDir()
	t.Setenv("OBSIDIAN_VAULT_DIR", root)
	writeNotes(t, root, "old/ABC-110 Move config.md", "ABC-120 One.md", "ABC-120 Two.md")
	for _, ref := range []string{"ABC-110", "ABC-120"} {
		if _, err := handleFind(findRequest{Ref: ref}); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Rename(filepath.Join(root, "old"), filepath.Join(root, "new")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(root, "ABC-120 Two.md")); err != nil {
		t.Fatal(err)
	}
	writeNotes(t, root, "ABC-111 Added later.md")

	tests := []struct {
		ref  string
		want string
	}{
		{ref: "ABC-110", want: filepath.Join(root, "new", "ABC-110 Move config.md")},
		{ref: "ABC-111", want: filepath.Join(root, "ABC-111 Added later.md")},
		{ref: "ABC-120", want: filepath.Join(root, "ABC-120 One.md")},
	}
	for _, tt := range tests {
		got, err := handleFind(findRequest{Ref: tt.ref})
		if err != nil {
			t.Fatal(err)
		}
		if got.Path != tt.want {
			t.Errorf("find %s = %#v; want %s", tt.ref, got, tt.want)
		}
	}
}

// The walk never returns a note reached through a symlink or one that became
// a folder, so the index must not either, or an agent could edit a file
// outside the vault.
func TestFindRejectsIndexedNoteThatLeftVault(t *testing.T) {
	tests := []struct {
		name   string
		change func(t *testing.T, root, outside string)
	}{
		{
			name: "note-became-link",
			change: func(t *testing.T, root, outside string) {
				note := filepath.Join(root, "sub", "ABC-300 Deep.md")
				mustDo(t, os.Remove(note))
				mustDo(t, os.Symlink(filepath.Join(outside, "ABC-300 Deep.md"), note))
			},
		},
		{
			name: "note-became-folder",
			change: func(t *testing.T, root, outside string) {
				note := filepath.Join(root, "sub", "ABC-300 Deep.md")
				mustDo(t, os.Remove(note))
				mustDo(t, os.Mkdir(note, 0o755))
			},
		},
		{
			name: "parent-became-link",
			change: func(t *testing.T, root, outside string) {
				mustDo(t, os.Rename(filepath.Join(root, "sub"), filepath.Join(outside, "sub")))
				mustDo(t, os.Symlink(filepath.Join(outside, "sub"), filepath.Join(root, "sub")))
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			useEmptyIndex(t)
			root := t.TempDir()
			outside := t.TempDir()
			t.Setenv("OBSIDIAN_VAULT_DIR", root)
			writeNotes(t, root, "sub/ABC-300 Deep.md")
			writeNotes(t, outside, "ABC-300 Deep.md")
			if _, err := handleFind(findRequest{Ref: "ABC-300"}); err != nil {
				t.Fatal(err)
			}
			tt.change(t, root, outside)

			got, err := handleFind(findRequest{Ref: "ABC-300"})

			if err != nil {
				t.Fatal(err)
			}
			if got.Status != "not_found" {
				t.Fatalf("find = %#v; want not_found", got)
			}
		})
	}
}

// An exact note written through the broker must win over the prefix match the
// index held, or find would keep returning the older, weaker match.
func TestFindSeesNoteWrittenThroughBroker(t *testing.T) {
	useEmptyIndex(t)
	root := t.TempDir()
	t.Setenv("OBSIDIAN_VAULT_DIR", root)
	writeNotes(t, root, "ABC-110 Move config.md")
	if _, err := handleFind(findRequest{Ref: "ABC-110"}); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/write", strings.NewReader(`{"path":"ABC-110.md","body":"# Exact"}`))
	newBrokerMux().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("write status = %d, body %s", rec.Code, rec.Body.String())
	}

	got, err := handleFind(findRequest{Ref: "ABC-110"})

	if err != nil {
		t.Fatal(err)
	}
	if got.Path != filepath.Join(root, "ABC-110.md") {
		t.Fatalf("find = %#v; want the exact note", got)
	}
}

// Clears the broker's global note index now and after the test, so no test
// reads notes another test indexed.
func useEmptyIndex(t *testing.T) {
	t.Helper()
	notesIndex.forget()
	t.Cleanup(notesIndex.forget)
}

// Fails the test at once when a setup step returns an error.
func mustDo(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

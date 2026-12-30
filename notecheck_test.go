package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A sync that uploads a note without its text replaces the good copies on
// other devices, so sync-now must refuse before ob runs.
func TestSyncNowRefusesOnlyLostNotes(t *testing.T) {
	tests := []struct {
		name       string
		notes      map[string]string
		hadText    []string
		allowEmpty []string
		wantLost   []string
	}{
		{
			name:     "zero bytes from a disk trim",
			notes:    map[string]string{"a.md": "\x00\x00\x00", "b.md": "text"},
			wantLost: []string{"a.md"},
		},
		{
			name: "zero bytes past the first read",
			notes: map[string]string{
				"big.md":  strings.Repeat("\x00", 600),
				"tail.md": strings.Repeat("\x00", 600) + "text",
			},
			wantLost: []string{"big.md"},
		},
		{
			name:     "emptied since last sync",
			notes:    map[string]string{"plan.md": ""},
			hadText:  []string{"plan.md"},
			wantLost: []string{"plan.md"},
		},
		{
			name:       "emptied on purpose and allowed",
			notes:      map[string]string{"plan.md": ""},
			hadText:    []string{"plan.md"},
			allowEmpty: []string{"plan.md"},
		},
		{
			name:  "always empty",
			notes: map[string]string{"stub.md": ""},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ran := setupSyncVault(t, tt.notes, tt.hadText)

			_, err := syncNow(tt.allowEmpty)

			if len(tt.wantLost) == 0 {
				if err != nil {
					t.Fatalf("sync refused: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("expected refusal")
			}
			count := fmt.Sprintf("%d note(s)", len(tt.wantLost))
			if !strings.Contains(err.Error(), count) {
				t.Fatalf("refusal %q does not count %s", err, count)
			}
			for _, path := range tt.wantLost {
				if !strings.Contains(err.Error(), path) {
					t.Fatalf("refusal %q does not name %s", err, path)
				}
			}
			if _, statErr := os.Stat(ran); statErr == nil {
				t.Fatal("ob sync ran despite the refusal")
			}
		})
	}
}

// The refusal must stay short enough to read, so it names only five notes.
func TestSyncNowRefusalNamesFiveNotes(t *testing.T) {
	notes := map[string]string{}
	for i := range 7 {
		notes[fmt.Sprintf("n%d.md", i)] = "\x00"
	}
	setupSyncVault(t, notes, nil)

	_, err := syncNow(nil)

	if err == nil {
		t.Fatal("expected refusal")
	}
	if !strings.Contains(err.Error(), "7 note(s)") || strings.Count(err.Error(), ".md") != 5 {
		t.Fatalf("refusal = %q, want a count of 7 and five paths", err)
	}
}

// The next sync knows a note had text only from the record of the last one.
func TestSyncNowRecordsNotesWithText(t *testing.T) {
	setupSyncVault(t, map[string]string{"plan.md": "text"}, nil)
	if _, err := syncNow(nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vaultDir(), "plan.md"), nil, 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := syncNow(nil)

	if err == nil || !strings.Contains(err.Error(), "plan.md") {
		t.Fatalf("err = %v, want a refusal naming plan.md", err)
	}
}

// Makes a vault with notes, a record that lists hadText, and an ob stub
// that reports a linked vault. Returns the file the stub writes when it syncs.
func setupSyncVault(t *testing.T, notes map[string]string, hadText []string) string {
	t.Helper()
	root := t.TempDir()
	binDir := t.TempDir()
	t.Setenv("OBSIDIAN_VAULT_DIR", root)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))
	ran := filepath.Join(binDir, "synced")
	script := fmt.Sprintf("#!/bin/sh\ncase \"$1\" in\n  sync-status) echo linked ;;\n  sync) touch %q ;;\nesac\n", ran)
	if err := os.WriteFile(filepath.Join(binDir, "ob"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	for path, body := range notes {
		if err := os.WriteFile(filepath.Join(root, path), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	record := map[string]bool{}
	for _, path := range hadText {
		record[path] = true
	}
	writeNotesWithText(t, record)
	return ran
}

// Writes the record of notes that had text at the last sync.
func writeNotesWithText(t *testing.T, record map[string]bool) {
	t.Helper()
	path, err := findTextRecordPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, body, 0o644); err != nil {
		t.Fatal(err)
	}
}

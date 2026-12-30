package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// The most lost notes that a refusal names. A note has lost its text when it
// is empty but had text at the last sync, or holds only zero bytes.
const lostNotesShown = 5

// Returns an error naming the first lost notes, so a sync cannot copy one over
// the good copies on other devices. Notes in allowEmpty, as vault-relative
// paths, always pass.
func checkNotesKeepText(ctx context.Context, allowEmpty []string) error {
	hadText, err := loadNotesWithText()
	if err != nil {
		// Without the record only zero-byte notes show; empty notes look
		// as they would if the user emptied them.
		hadText = map[string]bool{}
	}
	allowed := map[string]bool{}
	for _, path := range allowEmpty {
		allowed[filepath.ToSlash(strings.TrimSpace(path))] = true
	}
	lost, err := findLostNotes(ctx, hadText, allowed)
	if err != nil {
		return newNOBSError(NOBSErrUnexpected, "cannot check notes before sync: %v", err)
	}
	if len(lost) == 0 {
		return nil
	}
	shown := lost[:min(len(lost), lostNotesShown)]
	return newNOBSError(
		NOBSErrForbidden,
		"sync refused: %d note(s) lost their text: %s; restore them, or pass --allow-empty PATH for a note emptied on purpose",
		len(lost),
		strings.Join(shown, ", "),
	)
}

// Lists lost notes in walk order, so the first ones shown are stable.
func findLostNotes(ctx context.Context, hadText, allowed map[string]bool) ([]string, error) {
	notes, err := listVaultNotes()
	if err != nil {
		return nil, err
	}
	isLost := make([]bool, len(notes))
	err = forEachNote(ctx, notes, func(i int) error {
		if allowed[notes[i].relPath] {
			return nil
		}
		lostText, err := isNoteTextLost(notes[i].fullPath, hadText[notes[i].relPath])
		if errors.Is(err, fs.ErrNotExist) {
			// Deleted since the walk listed it, as Obsidian may do meanwhile.
			return nil
		}
		isLost[i] = lostText
		return err
	})
	if err != nil {
		return nil, err
	}
	var lost []string
	for i, note := range notes {
		if isLost[i] {
			lost = append(lost, note.relPath)
		}
	}
	return lost, nil
}

type vaultNote struct {
	fullPath string
	relPath  string
}

func listVaultNotes() ([]vaultNote, error) {
	var notes []vaultNote
	err := walkVaultNotes(func(fullPath, relPath string) error {
		notes = append(notes, vaultNote{fullPath: fullPath, relPath: relPath})
		return nil
	})
	return notes, err
}

// How many notes are read at once. Each read over a network share waits
// mostly on the server, so one at a time takes over two minutes for 5,700.
const noteReaders = 16

// Calls visit with each index of notes from noteReaders goroutines, and
// returns the first error. It stops handing out notes once ctx ends or a
// visit fails.
func forEachNote(ctx context.Context, notes []vaultNote, visit func(i int) error) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	next := make(chan int)
	var wg sync.WaitGroup
	for range noteReaders {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				if err := visit(i); err != nil {
					cancel(err)
				}
			}
		}()
	}
	for i := range notes {
		if ctx.Err() != nil {
			break
		}
		next <- i
	}
	close(next)
	wg.Wait()
	return context.Cause(ctx)
}

// Reads only the start of a note unless it is all zero bytes, since reading
// every note in full over a network share takes longer than a sync may.
func isNoteTextLost(fullPath string, hadText bool) (bool, error) {
	file, err := os.Open(fullPath)
	if err != nil {
		return false, err
	}
	defer file.Close()
	head := make([]byte, 512)
	n, err := io.ReadFull(file, head)
	readWholeNote := errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
	failed := err != nil
	if failed && !readWholeNote {
		return false, err
	}
	if n == 0 {
		return hadText, nil
	}
	if !isAllZeroBytes(head[:n]) {
		return false, nil
	}
	if readWholeNote {
		return true, nil
	}
	rest, err := io.ReadAll(file)
	if err != nil {
		return false, err
	}
	return isAllZeroBytes(rest), nil
}

func isAllZeroBytes(body []byte) bool {
	return len(bytes.Trim(body, "\x00")) == 0
}

// Records each note that has text now, for the next sync's check.
func saveNotesWithText(ctx context.Context) error {
	notes, err := listVaultNotes()
	if err != nil {
		return err
	}
	hasText := make([]bool, len(notes))
	err = forEachNote(ctx, notes, func(i int) error {
		info, err := os.Stat(notes[i].fullPath)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		hasText[i] = info.Size() > 0
		return nil
	})
	if err != nil {
		return err
	}
	hadText := map[string]bool{}
	for i, note := range notes {
		if hasText[i] {
			hadText[note.relPath] = true
		}
	}
	path, err := findTextRecordPath()
	if err != nil {
		return err
	}
	body, err := json.Marshal(hadText)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return atomicWriteFile(path, body, 0o644)
}

// A missing record, as before the first sync, is an empty one.
func loadNotesWithText() (map[string]bool, error) {
	path, err := findTextRecordPath()
	if err != nil {
		return nil, err
	}
	body, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]bool{}, nil
	}
	if err != nil {
		return nil, err
	}
	hadText := map[string]bool{}
	if err := json.Unmarshal(body, &hadText); err != nil {
		return nil, err
	}
	return hadText, nil
}

// The record sits in ob's config folder, outside the vault, so no sync copies
// it. A Docker broker can write only that folder, which outlives the container.
func findTextRecordPath() (string, error) {
	settings, err := settingsPath()
	if err != nil {
		return "", err
	}
	configHome := filepath.Dir(filepath.Dir(settings))
	sum := sha256.Sum256([]byte(vaultDir()))
	name := hex.EncodeToString(sum[:8]) + ".json"
	return filepath.Join(configHome, "obsidian-headless", "nobs-notes-with-text", name), nil
}

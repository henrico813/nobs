package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

type searchRequest struct {
	Query string `json:"query"`
}

type notePathRequest struct {
	Path string `json:"path"`
}

type noteWriteRequest struct {
	Path string `json:"path"`
	Body string `json:"body"`
}

type patchRequest struct {
	Patch string `json:"patch"`
}

type syncNowRequest struct {
	AllowEmpty []string `json:"allow_empty,omitempty"`
}

type noteMoveRequest struct {
	Source      string `json:"source"`
	Destination string `json:"destination"`
}

type dailyRequest struct {
	Date string `json:"date,omitempty"`
}

// parseSearchCLI keeps multi-word queries intact.
func parseSearchCLI(args []string) (searchRequest, error) {
	query := strings.TrimSpace(strings.Join(args, " "))
	if query == "" {
		return searchRequest{}, newNOBSError(NOBSErrInvalidArgs, "search query is required")
	}
	return searchRequest{Query: query}, nil
}

// Takes exactly one reference. Ignores --json, which agent prompts pass,
// because find always prints JSON.
func parseFindCLI(args []string) (findRequest, error) {
	var refs []string
	for _, arg := range args {
		if arg != "--json" {
			refs = append(refs, arg)
		}
	}
	if len(refs) != 1 || strings.TrimSpace(refs[0]) == "" {
		return findRequest{}, newNOBSError(NOBSErrInvalidArgs, "find requires exactly one reference")
	}
	return findRequest{Ref: refs[0]}, nil
}

// Reads repeated --allow-empty PATH flags, each a note emptied on purpose.
func parseSyncNowCLI(args []string) (syncNowRequest, error) {
	var req syncNowRequest
	for i := 0; i < len(args); i++ {
		hasPath := i+1 < len(args)
		if args[i] != "--allow-empty" || !hasPath {
			return syncNowRequest{}, newNOBSError(NOBSErrInvalidArgs, "usage: nobs sync-now [--allow-empty PATH]...")
		}
		i++
		req.AllowEmpty = append(req.AllowEmpty, args[i])
	}
	return req, nil
}

func parsePathCLI(command string, args []string) (notePathRequest, error) {
	if len(args) != 1 || strings.TrimSpace(args[0]) == "" {
		return notePathRequest{}, newNOBSError(NOBSErrInvalidArgs, "%s requires exactly one path", command)
	}
	return notePathRequest{Path: strings.TrimSpace(args[0])}, nil
}

// parseWriteCLI reads note bodies from stdin so shell wrappers stay minimal.
func parseWriteCLI(command string, args []string, stdin io.Reader) (noteWriteRequest, error) {
	pathReq, err := parsePathCLI(command, args)
	if err != nil {
		return noteWriteRequest{}, err
	}
	body, err := io.ReadAll(stdin)
	if err != nil {
		return noteWriteRequest{}, newNOBSError(NOBSErrUnexpected, "%s", err.Error())
	}
	if strings.TrimSpace(string(body)) == "" {
		return noteWriteRequest{}, newNOBSError(NOBSErrInvalidArgs, "%s body is required on stdin", command)
	}
	return noteWriteRequest{Path: pathReq.Path, Body: string(body)}, nil
}

func parsePatchCLI(args []string, stdin io.Reader) (patchRequest, error) {
	if len(args) != 0 {
		return patchRequest{}, newNOBSError(NOBSErrInvalidArgs, "apply-patch reads unified diff content from stdin")
	}
	body, err := io.ReadAll(stdin)
	if err != nil {
		return patchRequest{}, newNOBSError(NOBSErrUnexpected, "%s", err.Error())
	}
	if strings.TrimSpace(string(body)) == "" {
		return patchRequest{}, newNOBSError(NOBSErrInvalidArgs, "apply-patch diff is required on stdin")
	}
	return patchRequest{Patch: string(body)}, nil
}

func parseMoveCLI(args []string) (noteMoveRequest, error) {
	if len(args) != 2 {
		return noteMoveRequest{}, newNOBSError(NOBSErrInvalidArgs, "move requires source and destination paths")
	}
	source := strings.TrimSpace(args[0])
	destination := strings.TrimSpace(args[1])
	if source == "" || destination == "" {
		return noteMoveRequest{}, newNOBSError(NOBSErrInvalidArgs, "move requires source and destination paths")
	}
	return noteMoveRequest{Source: source, Destination: destination}, nil
}

func parseDailyCLI(args []string) (dailyRequest, error) {
	if len(args) > 1 {
		return dailyRequest{}, newNOBSError(NOBSErrInvalidArgs, "daily accepts zero or one date")
	}
	if len(args) == 0 {
		return dailyRequest{}, nil
	}
	date := strings.TrimSpace(args[0])
	if date == "" {
		return dailyRequest{}, newNOBSError(NOBSErrInvalidArgs, "daily date must not be empty")
	}
	return dailyRequest{Date: date}, nil
}

func printJSON(value any) int {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(value); err != nil {
		return printCLIError(newNOBSError(NOBSErrUnexpected, "%s", err.Error()))
	}
	return 0
}

func printCLIError(err error) int {
	var nobsErr *NOBSError
	if errors.As(err, &nobsErr) {
		fmt.Fprintln(os.Stderr, nobsErr.Error())
		return int(nobsErr.Code)
	}
	fmt.Fprintln(os.Stderr, err)
	return int(NOBSErrUnexpected)
}

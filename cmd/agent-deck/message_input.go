package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"strings"
)

// resolveMessageInput merges the inline -m/--message value with --message-file.
// file may be a path or "-" to read stdin. Only one source may be set; returns
// "" when neither is. Trailing newlines are trimmed so the tmux paste does not
// submit a stray empty line after the message.
//
// The file form exists because a long multi-line prompt passed inline through
// a shell gets mangled (backticks, $, quotes) — the documented workaround was
// -m "$(cat task.md)", which still round-trips through shell quoting once.
func resolveMessageInput(inline, file string, stdin io.Reader) (string, error) {
	return resolveMessageInputLimited(inline, file, stdin, 0)
}

// A peer-shell hint reads no more than the mailbox can accept, even when the
// input is a pipe. Normal operator sends retain their existing input handling.
func resolveMessageInputLimited(inline, file string, stdin io.Reader, limit int) (string, error) {
	if file == "" {
		return inline, nil
	}
	if inline != "" {
		return "", fmt.Errorf("use either an inline message or --message-file, not both")
	}
	var data []byte
	var err error
	switch {
	case limit > 0:
		reader := stdin
		if file != "-" {
			f, err := os.Open(file)
			if err != nil {
				return "", fmt.Errorf("read message file: %w", err)
			}
			defer f.Close()
			reader = f
		}
		// Allow a trailing CRLF in addition to the message, then read one
		// extra byte to detect truncation instead of suggesting a partial send.
		data, err = io.ReadAll(io.LimitReader(reader, int64(limit)+3))
		if len(data) > limit+2 {
			return "", fmt.Errorf("peer message file exceeds the %d-byte body limit", limit)
		}
	case file == "-":
		data, err = io.ReadAll(stdin)
	default:
		data, err = os.ReadFile(file)
	}
	if err != nil {
		return "", fmt.Errorf("read message file: %w", err)
	}
	data = bytes.TrimRight(data, "\r\n")
	if limit > 0 && len(data) > limit {
		return "", fmt.Errorf("peer message file exceeds the %d-byte body limit", limit)
	}
	msg := string(data)
	if strings.TrimSpace(msg) == "" {
		return "", fmt.Errorf("message file '%s' is empty", file)
	}
	return msg, nil
}

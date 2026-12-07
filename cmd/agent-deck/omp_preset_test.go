package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"al.essio.dev/pkg/shellescape"
	"github.com/asheshgoplani/agent-deck/internal/peermsg"
)

func TestOmpPresetCLIRejectsAmbiguousInput(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"non-omp", []string{"-c", "codex", "--preset", "roles"}, "requires a direct OMP command"},
		{"opaque command", []string{"-c", "bash -c 'omp'", "--preset", "roles"}, "requires a direct OMP command"},
		{"empty flag", []string{"-c", "omp", "--preset="}, "non-empty preset name"},
		{"empty inline", []string{"-c", "omp --preset ''"}, "non-empty preset name"},
		{"missing inline", []string{"-c", "omp --preset"}, "non-empty preset name"},
		{"repeat flag", []string{"-c", "omp", "--preset", "roles", "--preset", "other"}, "only be specified once"},
		{"repeat inline", []string{"-c", "omp --preset roles --preset other"}, "only be specified once"},
		{"both forms", []string{"-c", "omp --preset roles", "--preset", "other"}, "only be specified once"},
		{"explicit model", []string{"-c", "omp --preset roles", "--model", "some-model"}, "cannot be combined with --model"},
		{"inline role", []string{"-c", "omp --smol=some-model", "--preset", "roles"}, "cannot be combined with --smol"},
		{"inline resume", []string{"-c", "omp --resume other-session --preset roles"}, "Agent Deck manages --resume"},
		{"wrapper suffix", []string{"-c", "omp", "--wrapper", "{command} --preset roles"}, "pass OMP arguments with -c or --preset"},
		{"replacement wrapper", []string{"-c", "omp", "--preset", "roles", "--wrapper", "omp"}, "must include {command}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := ompPresetCLI(t, t.TempDir(), "", append([]string{"add", "."}, tc.args...)...)
			if err == nil || !strings.Contains(out, tc.want) {
				t.Fatalf("add %v: want an error containing %q, got %v\n%s", tc.args, tc.want, err, out)
			}
		})
	}
}

func TestOmpPresetCLILifecycle(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("requires tmux")
	}
	home := t.TempDir()
	project := t.TempDir()
	bin := filepath.Join(home, "bin")
	config := filepath.Join(home, "config", "agent-deck")
	for _, dir := range []string{bin, config} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := os.WriteFile(filepath.Join(config, "config.toml"), []byte(`[omp]
 default_model = "wrong-main"
 smol_model = "wrong-smol"
 slow_model = "wrong-slow"
 plan_model = "wrong-plan"
 max_time = "1h"
`), 0o600); err != nil {
		t.Fatal(err)
	}
	fake := `#!/bin/bash
set -eu
[ "$AGENTDECK_PROFILE" = _test ]
[ -d "$AGENTDECK_OMP_PEER_DIR" ]
[ -f "$AGENTDECK_OMP_DIR/.agent-deck-identity.mjs" ]
printf '%s\0' "$AGENTDECK_INSTANCE_ID" "${TEST_OMP_WRAPPER:-}" "$@" > "$AGENTDECK_OMP_DIR/argv"
id="$AGENTDECK_INSTANCE_ID-native"
fresh="$AGENTDECK_OMP_DIR/.agent-deck-fresh-pending.$AGENTDECK_OMP_LAUNCH_ID"
if [ -f "$fresh" ]; then
  id="$AGENTDECK_INSTANCE_ID-fresh"
  rm -f "$fresh"
fi
file="$AGENTDECK_OMP_DIR/start_$id.jsonl"
printf '{"type":"session","id":"%s"}\n' "$id" > "$file"
printf '1\n%s\n%s\nsaved\n%s\n' "$file" "$id" "$AGENTDECK_OMP_LAUNCH_ID" > "$AGENTDECK_OMP_DIR/.agent-deck-active-session.$AGENTDECK_OMP_LAUNCH_ID"
printf '{"instance_id":"%s","launch_id":"%s","session_id":"%s","session_file":"%s","identity_ready":true}\n' "$AGENTDECK_INSTANCE_ID" "$AGENTDECK_OMP_LAUNCH_ID" "$id" "$file" > "$AGENTDECK_OMP_DIR/.agent-deck-omp-status.$AGENTDECK_OMP_LAUNCH_ID.json"
printf '╭── π  > waiting for input\n'
while IFS= read -r line; do printf '%s\n' "$line" >> "$AGENTDECK_OMP_DIR/input"; done
`
	if err := os.WriteFile(filepath.Join(bin, "omp"), []byte(fake), 0o700); err != nil {
		t.Fatal(err)
	}
	const preset = "antigravity-gemini-4-neon-hydrogen"
	const inline = "roles 'literal' $HOME; &"
	const message = "say hi\nfrom a file\n"
	messagePath := filepath.Join(home, "task.md")
	if err := os.WriteFile(messagePath, []byte(message), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(self string, args ...string) string {
		t.Helper()
		got, err := ompPresetCLI(t, home, self, args...)
		if err != nil {
			t.Fatalf("%v: %v\n%s", args, err, got)
		}
		return got
	}
	jsonResult := func(self string, args ...string) map[string]any {
		t.Helper()
		out := run(self, append(args, "--json")...)
		var result map[string]any
		if err := json.Unmarshal([]byte(out), &result); err != nil {
			t.Fatalf("%v: decode %q: %v", args, out, err)
		}
		return result
	}
	checkShow := func(id, want string) {
		t.Helper()
		if show := jsonResult("", "session", "show", id); show["preset"] != want || show["tool"] != "omp" || show["model_id"] != nil {
			t.Fatalf("wrong preset/tool/model from session show: %#v", show)
		}
		if show := run("", "session", "show", id); !strings.Contains(show, "Preset:  "+want+"\n") || strings.Contains(show, "tool default") {
			t.Fatalf("text session show hides or contradicts preset:\n%s", show)
		}
	}
	rowDir := func(id string) string { return filepath.Join(home, ".omp", "agent-deck", id) }
	rootFile := func(id string) string { return filepath.Join(rowDir(id), "start_"+id+"-native.jsonl") }
	checkCapture := func(id, wantPreset, wantWrapper string, want ...string) []string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(rowDir(id), "argv"))
		if err != nil {
			t.Fatal(err)
		}
		argv := strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00")
		if len(argv) < 2 || argv[0] != id || argv[1] != wantWrapper {
			t.Fatalf("bad peer identity or wrapper environment: %q", argv)
		}
		for _, flag := range []string{"--model", "--smol", "--slow", "--plan"} {
			if slices.Contains(argv[2:], flag) {
				t.Errorf("configured role %q leaked into preset launch: %q", flag, argv)
			}
		}
		for _, pair := range [][]string{{"--preset", wantPreset}, {"--max-time", "1h"}, {"--session-dir", rowDir(id)}, {"--extension", filepath.Join(rowDir(id), ".agent-deck-identity.mjs")}, want} {
			if len(pair) == 0 {
				continue
			}
			i := slices.Index(argv[2:], pair[0]) + 2
			if i == 1 || i+len(pair) > len(argv) || !slices.Equal(argv[i:i+len(pair)], pair) || slices.Contains(argv[i+1:], pair[0]) {
				t.Errorf("want exactly one %q in argv, got %q", pair, argv)
			}
		}
		return argv[2:]
	}

	parent := jsonResult("", "launch", project, "-t", "preset-parent", "-c", "omp", "--preset", preset, "--wrapper", "export TEST_OMP_WRAPPER=applied; {command}", "--no-parent", "-m", "say hi")
	parentID, _ := parent["id"].(string)
	checkCapture(parentID, preset, "applied")
	checkShow(parentID, preset)
	if input, err := os.ReadFile(filepath.Join(rowDir(parentID), "input")); err != nil || !strings.Contains(string(input), "say hi") {
		t.Fatalf("inline launch message did not reach provider: %q, %v", input, err)
	}
	run("", "session", "restart-fresh", parentID)
	if argv := checkCapture(parentID, preset, "applied"); slices.Contains(argv, "--resume") || slices.Contains(argv, "--fork") {
		t.Fatalf("fresh restart selected prior history: %q", argv)
	}

	child := jsonResult(parentID, "launch", project, "-t", "inline-preset", "-c", "omp --preset "+shellescape.Quote(inline)+" --system-prompt '--print'", "--message-file", messagePath, "--no-wait")
	childID, _ := child["id"].(string)
	if child["transport"] != "inbox" || child["message_id"] == nil {
		t.Fatalf("managed launch did not hand off the message to the inbox: %#v", child)
	}
	checkCapture(childID, inline, "", "--system-prompt", "--print")
	checkShow(childID, inline)
	inbox := run(childID, "message", "read", "--json")
	var pending []peermsg.Message
	if err := json.Unmarshal([]byte(inbox), &pending); err != nil {
		t.Fatalf("decode inbox: %v\n%s", err, inbox)
	}
	if !slices.ContainsFunc(pending, func(msg peermsg.Message) bool {
		return msg.ID == child["message_id"] && msg.SenderID == parentID && msg.RecipientID == childID && msg.Body == strings.TrimRight(message, "\n")
	}) {
		t.Fatalf("managed launch did not persist the message file for the right peer: %s", inbox)
	}

	run("", "session", "restart", "--force", childID)
	checkCapture(childID, inline, "", "--resume", rootFile(childID))
	fork := jsonResult("", "session", "fork", childID, "-t", "preset-fork")
	forkID, _ := fork["new_id"].(string)
	checkCapture(forkID, inline, "", "--fork", rootFile(childID))
	checkShow(forkID, inline)
	run("", "session", "restart", "--force", forkID)
	checkCapture(forkID, inline, "", "--resume", rootFile(forkID))

	added := jsonResult("", "add", project, "-t", "preset-added", "-c", "omp --preset="+preset+" -- 'literal prompt'", "--no-parent")
	addedID, _ := added["id"].(string)
	checkShow(addedID, preset)
	run("", "session", "start", addedID)
	if argv := checkCapture(addedID, preset, "", "--", "literal prompt"); slices.Index(argv, "--") < slices.Index(argv, "--preset") {
		t.Fatalf("OMP cannot apply a preset passed after the prompt separator: %q", argv)
	}
}

func ompPresetCLI(t *testing.T, home, identity string, args ...string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], append([]string{"-p", "_test"}, args...)...)
	cmd.Env = append(os.Environ(),
		"TEST_OMP_CLI_HELPER=1",
		"HOME="+home,
		"XDG_CONFIG_HOME="+filepath.Join(home, "config"),
		"XDG_DATA_HOME="+filepath.Join(home, "data"),
		"XDG_CACHE_HOME="+filepath.Join(home, "cache"),
		"XDG_STATE_HOME="+filepath.Join(home, "state"),
		"AGENTDECK_INSTANCE_ID="+identity,
	)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/peermsg"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

func TestCLIFlagContractProcess(t *testing.T) {
	if os.Getenv("AGENT_DECK_TASK6_HELPER_PROCESS") != "cli-contracts" {
		return
	}
	i := slices.Index(os.Args, "--")
	os.Args = append([]string{"agent-deck"}, os.Args[i+1:]...)
	runAgentDeckMain()
	os.Exit(0)
}

func runCLIFlagContract(t *testing.T, args ...string) (stdout, stderr string, status error) {
	t.Helper()
	cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestCLIFlagContractProcess$", "--"}, args...)...)
	cmd.Env = append(os.Environ(), "AGENT_DECK_TASK6_HELPER_PROCESS=cli-contracts")
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	status = cmd.Run()
	return out.String(), errOut.String(), status
}

func TestCLIConstrainedFlagHelpAndErrors(t *testing.T) {
	tests := []struct {
		name          string
		command, args []string
		want          []string
	}{
		{"duration syntax", []string{"session", "send"}, []string{"--timeout", "50", "worker", "ping"}, []string{"--timeout", "positive", "10m"}},
		{"negative acknowledgment", []string{"message", "send"}, []string{"--wait-for-ack", "-1s", "worker", "ping"}, []string{"--wait-for-ack", "0-30s", "20s"}},
		{"invalid acknowledgment", []string{"message", "send"}, []string{"--wait-for-ack=soon", "worker", "ping"}, []string{"--wait-for-ack", "0-30s", "20s"}},
		{"missing acknowledgment duration", []string{"message", "send"}, []string{"--wait-for-ack"}, []string{"--wait-for-ack", "0-30s", "20s"}},
		{"bounded page", []string{"message", "read"}, []string{"--limit=201"}, []string{"--limit", "200", "50"}},
		{"sequence cursor", []string{"message", "read"}, []string{"--after=-1"}, []string{"--after", "non-negative", "42"}},
		{"strict wait", []string{"message", "wait"}, []string{"--timeout=31s"}, []string{"--timeout", "0-30s", "10s"}},
		{"enum", []string{"agent-context"}, []string{"--format=html"}, []string{"--format", "plain, hook-json", "--format hook-json"}},
		{"timestamp", []string{"session", "wait"}, []string{"--since=yesterday", "worker"}, []string{"--since", "RFC3339", "2026-01-02T15:04:05Z"}},
		{"non-negative integer", []string{"group", "create"}, []string{"--max-concurrent=-2", "group"}, []string{"--max-concurrent", "non-negative", "--max-concurrent 2"}},
		{"fraction", []string{"fleet", "status"}, []string{"--dead-fraction=NaN"}, []string{"--dead-fraction", "0 < fraction <= 1", "0.5"}},
		{"structured assignment", []string{"session", "restart"}, []string{"--env=INVALID", "worker"}, []string{"--env", "KEY=VALUE", "LOG_LEVEL=debug"}},
		{"port", []string{"watcher", "create"}, []string{"--port=65536", "webhook", "--name", "sample"}, []string{"--port", "1 to 65535", "8080"}},
		{"secure URL", []string{"hub", "serve"}, []string{"--url=http://hub.example.com"}, []string{"--url", "wss://", "wss://hub.example.com:8421"}},
		{"UUID", []string{"add"}, []string{"--resume-session=not-a-uuid", "-c", "claude"}, []string{"--resume-session", "8-4-4-4-12", "91fd7978-1a2b-3c4d-5e6f-7a8b9c0d1e2f"}},
		{"switch dependency", []string{"web"}, []string{"--push-test-every=10s"}, []string{"--push-test-every", "--push", "10s"}},
		{"conditional enum", []string{"message", "notify"}, []string{"--producer=invalid", "worker", "ping"}, []string{"--producer", "operator, heartbeat, watchdog, goal-manager, or completion-wake", "--producer heartbeat"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			helpOut, helpErr, err := runCLIFlagContract(t, append(slices.Clone(tc.command), "--help")...)
			if err != nil {
				t.Fatalf("help failed: %v\n%s%s", err, helpOut, helpErr)
			}
			out, errOut, err := runCLIFlagContract(t, append(slices.Clone(tc.command), tc.args...)...)
			if err == nil {
				t.Fatalf("invalid input accepted: %s%s", out, errOut)
			}
			for _, want := range tc.want {
				if !strings.Contains(helpOut+helpErr, want) {
					t.Errorf("help lacks %q:\n%s%s", want, helpOut, helpErr)
				}
				if !strings.Contains(out+errOut, want) {
					t.Errorf("error lacks %q:\n%s%s", want, out, errOut)
				}
			}
		})
	}
}

func TestCLIHubUsageShowsRequiredOperands(t *testing.T) {
	tests := []struct {
		command string
		want    string
	}{
		{"join", "wss://host:port --token <invite-token>"},
		{"nodes promote", "<node-id>"},
		{"nodes demote", "<node-id>"},
		{"nodes rename", "<node-id> <name>"},
		{"nodes revoke", "<node-id>"},
		{"trust allow", "<node-id-or-name>"},
		{"trust deny", "<node-id-or-name>"},
		{"invites revoke", "<invite-id-or-token>"},
	}
	for _, tc := range tests {
		t.Run(tc.command, func(t *testing.T) {
			args := append([]string{"hub"}, strings.Fields(tc.command)...)
			for _, help := range []bool{true, false} {
				invocation := slices.Clone(args)
				if help {
					invocation = append(invocation, "--help")
				}
				out, errOut, err := runCLIFlagContract(t, invocation...)
				if (err == nil) != help {
					t.Fatalf("%v: unexpected status %v; output:\n%s%s", invocation, err, out, errOut)
				}
				_, usage, ok := strings.Cut(strings.ToLower(out+errOut), "usage:")
				line, _, _ := strings.Cut(usage, "\n")
				if !ok || !strings.Contains(line, tc.want) {
					t.Errorf("%v: synopsis should include %q; output:\n%s%s", invocation, tc.want, out, errOut)
				}
			}
		})
	}

	t.Run("join without token", func(t *testing.T) {
		out, errOut, err := runCLIFlagContract(t, "hub", "join", "wss://hub.example.com:8421")
		output := out + errOut
		if err == nil || !strings.Contains(output, "--token is required") ||
			!strings.Contains(output, "wss://host:port --token <invite-token>") {
			t.Fatalf("missing token should show the required syntax; status %v, output:\n%s", err, output)
		}
	})
}

func seedCLIFlagContractPeers(t *testing.T) (profile, recipient string) {
	t.Helper()
	t.Setenv("AGENT_DECK_HOME", filepath.Join(t.TempDir(), "deck"))
	const profileName = "qa-peers"
	const recipientID = "receiver-1234567890"
	storage, err := session.NewStorageWithProfile(profileName)
	if err != nil {
		t.Fatal(err)
	}
	defer storage.Close()
	if err := storage.Save([]*session.Instance{{ID: "sender", Title: "Caller"}, {ID: recipientID, Title: "Peer's title"}}); err != nil {
		t.Fatal(err)
	}
	return profileName, recipientID
}

func TestCLIWaitForAckClampsWithoutPollutingJSON(t *testing.T) {
	profile, recipient := seedCLIFlagContractPeers(t)
	t.Setenv("AGENTDECK_INSTANCE_ID", "sender")
	send := []string{"-p", profile, "message", "send", "--id", "retry", "--json"}
	body := []string{recipient, "hello"}
	for _, duration := range []string{"0s", "20ms", "30s", "60s"} {
		if duration == "20ms" {
			t.Setenv("AGENTDECK_INSTANCE_ID", recipient)
			out, errOut, err := runCLIFlagContract(t, "-p", profile, "message", "ack", "retry")
			if err != nil {
				t.Fatalf("ack: %v\n%s%s", err, out, errOut)
			}
			t.Setenv("AGENTDECK_INSTANCE_ID", "sender")
		}
		t.Run(duration, func(t *testing.T) {
			args := append(slices.Clone(send), "--wait-for-ack", duration)
			out, errOut, err := runCLIFlagContract(t, append(args, body...)...)
			var receipt peermsg.Message
			if err != nil || json.Unmarshal([]byte(out), &receipt) != nil || receipt.ID != "retry" || (receipt.AcknowledgedAt != nil) != (duration != "0s") {
				t.Fatalf("send: %v\nstdout: %s\nstderr: %s", err, out, errOut)
			}
			if duration == "60s" {
				for _, want := range []string{"warning", "--wait-for-ack", "60s", "30s"} {
					if !strings.Contains(strings.ToLower(errOut), want) {
						t.Errorf("warning lacks %q: %s", want, errOut)
					}
				}
			} else if errOut != "" {
				t.Errorf("unexpected stderr: %s", errOut)
			}
		})
	}
}

func TestCLISessionSendSuggestsExactPeerCommand(t *testing.T) {
	profile, recipient := seedCLIFlagContractPeers(t)
	const body = "-- don't expand $HOME or `pwd`; one\n\033[2Jtwo"
	path := filepath.Join(t.TempDir(), "body.txt")
	if err := os.WriteFile(path, []byte(body+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	base := []string{"-p", profile, "session", "send", "Peer's title"}
	var suggested []string
	for _, source := range [][]string{{"--", body}, {"--message-file", path}} {
		t.Setenv("AGENTDECK_INSTANCE_ID", "sender")
		out, errOut, err := runCLIFlagContract(t, append(slices.Clone(base), source...)...)
		if err == nil {
			t.Fatalf("managed session send accepted: %s%s", out, errOut)
		}
		_, hint, ok := strings.Cut(out+errOut, "agent-deck -p ")
		if strings.ContainsRune(out+errOut, '\033') {
			t.Fatal("terminal control sequence printed directly")
		}
		if !ok {
			t.Fatalf("missing copyable command: %s%s", out, errOut)
		}
		// Parse the exact suggested command with a shell. The function records
		// its argv instead of sending anything or executing a real Agent Deck.
		cmd := exec.Command("bash", "-c", `function agent-deck { printf '%s\0' "$@"; }`+"\nagent-deck -p "+hint)
		got, err := cmd.Output()
		want := strings.Join([]string{"-p", profile, "message", "send", "--", recipient, body, ""}, "\x00")
		if err != nil || string(got) != want {
			t.Fatalf("shell round trip: got %q (%v), want %q", got, err, want)
		}
		suggested = strings.Split(strings.TrimSuffix(string(got), "\x00"), "\x00")
	}

	profileDir, err := session.GetProfileDir(profile)
	if err != nil {
		t.Fatal(err)
	}
	mail, err := peermsg.Open(profileDir)
	if err != nil {
		t.Fatal(err)
	}
	defer mail.Close()
	if pending, err := mail.Pending(context.Background(), recipient, 0, 0); err != nil || len(pending) != 0 {
		t.Fatalf("suggesting a peer command must not send anything: %v, %v", pending, err)
	}
	if out, errOut, err := runCLIFlagContract(t, suggested...); err != nil {
		t.Fatalf("suggested command failed: %v, %s%s", err, out, errOut)
	}
	if pending, err := mail.Pending(context.Background(), recipient, 0, 0); err != nil || len(pending) != 1 || pending[0].Body != body {
		t.Fatalf("suggested command did not send exactly the original message: %v, %v", pending, err)
	}

	t.Setenv("AGENTDECK_INSTANCE_ID", "")
	out, errOut, err := runCLIFlagContract(t, append(slices.Clone(base), "hello")...)
	if err == nil || !strings.Contains(out+errOut, "is not running") || strings.Contains(out+errOut, "message send") {
		t.Fatalf("ordinary send did not reach the running-session check: %v, %s%s", err, out, errOut)
	}
}

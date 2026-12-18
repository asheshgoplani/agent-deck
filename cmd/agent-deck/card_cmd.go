package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
	"github.com/asheshgoplani/agent-deck/internal/cards"
)

const cardUsage = `Usage: agent-deck card <command> [options]

Ask the paired phone for a signed decision. Set AGENTDECK_CARD_TOKEN
to this session's capability (docs/cards.md). All output is JSON.

Commands:
  ask --type approve --title "Continue?" [--detail TEXT] [--timeout 10m]
  ask --type pick-one --title "Which?" --option A --option B
  ask --type secret --title "New login" --sink bitwarden|keychain
  ask --type TEMPLATE --field NAME=VALUE  request a template
  open [same options]   create and return immediately
  wait ID               wait for a final answer
  list                  this session's cards and recent results
  cancel ID             withdraw a pending card

Use --json with any command. Never put secrets in arguments or card text.

Exit codes for ask and wait:
  0  approved
  2  denied
  3  expired or cancelled
  1  error (including a failed secret save or a refused card)`

func configuredCards() (*cards.Desk, error) {
	key := os.Getenv("AGENTDECK_CARD_OWNER_KEY")
	if key == "" {
		return nil, nil
	}
	path, err := agentpaths.EffectiveConfigPath("cards.toml")
	if err != nil {
		return nil, err
	}
	return cards.Load(path, key)
}

func handleCard(args []string) {
	if err := runCard(args, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "card:", err)
		exitCLI(cardExitCode(err))
	}
}

// cardFinal is a final state other than approved, reported by ask or wait.
type cardFinal struct{ state string }

func (e cardFinal) Error() string { return e.state }

// cardExitCode maps runCard's error to the documented exit codes.
func cardExitCode(err error) int {
	var final cardFinal
	switch {
	case err == nil:
		return 0
	case errors.As(err, &final) && final.state == "denied":
		return 2
	case errors.As(err, &final):
		return 3
	}
	return 1
}

func runCard(args []string, out io.Writer) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprintln(out, cardUsage)
		return nil
	}
	cmd := args[0]
	fs := flag.NewFlagSet("card", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Bool("json", true, "print JSON")
	req := cards.Request{Action: cmd}
	var fields, options stringValues
	nargs := 0
	switch cmd {
	case "ask", "open":
		req.Action = "open"
		fs.StringVar(&req.Type, "type", "approve", "card kind or template")
		fs.StringVar(&req.Title, "title", "", "card title")
		fs.StringVar(&req.Detail, "detail", "", "plain text details")
		fs.StringVar(&req.Sink, "sink", "", "secret destination")
		fs.DurationVar(&req.Timeout, "timeout", 10*time.Minute, "card lifetime")
		fs.Var(&options, "option", "pick-one option")
		fs.Var(&fields, "field", "template field")
	case "wait", "cancel":
		nargs = 1
		if cmd == "wait" {
			req.Action = "status"
		}
	case "list":
	default:
		return errors.New(cardUsage)
	}
	err := fs.Parse(normalizeArgs(fs, args[1:]))
	if errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(out, cardUsage)
		return nil
	}
	if err != nil || fs.NArg() != nargs {
		return errors.New(cardUsage)
	}
	req.ID = fs.Arg(0)
	req.Options = options
	req.Fields = make(map[string]string)
	for _, f := range fields {
		k, v, ok := strings.Cut(f, "=")
		if !ok || k == "" || v == "" || req.Fields[k] != "" {
			return errors.New("expected unique --field NAME=VALUE")
		}
		req.Fields[k] = v
	}
	token := os.Getenv("AGENTDECK_CARD_TOKEN")
	if token == "" {
		return errors.New("set AGENTDECK_CARD_TOKEN for this session (docs/cards.md)")
	}
	port := os.Getenv("AGENTDECK_CARD_PORT")
	if port == "" {
		port = "8420"
	}
	portNumber, err := strconv.ParseUint(port, 10, 16)
	if err != nil || portNumber == 0 {
		return errors.New("invalid AGENTDECK_CARD_PORT")
	}
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	for {
		b, err := cardCall(client, portNumber, token, req)
		if err != nil {
			return err
		}
		var res cards.Result
		if cmd != "list" {
			if err := json.Unmarshal(b, &res); err != nil || res.ID == "" {
				return errors.New("invalid card response")
			}
			if (cmd == "ask" || cmd == "wait") && res.State == "pending" {
				req = cards.Request{Action: "status", ID: res.ID}
				time.Sleep(time.Second)
				continue
			}
		}
		if _, err = out.Write(b); err != nil {
			return err
		}
		if res.Error != "" {
			return errors.New("secret sink failed")
		}
		if cmd == "ask" || cmd == "wait" {
			switch res.State {
			case "approved":
			case "denied", "expired", "cancelled":
				return cardFinal{res.State}
			default:
				return errors.New("unexpected card state")
			}
		}
		return nil
	}
}

func cardCall(client *http.Client, port uint64, token string, r cards.Request) ([]byte, error) {
	origin := "http://127.0.0.1:" + strconv.FormatUint(port, 10)
	body, err := json.Marshal(r)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequest(http.MethodPost, origin+"/api/card-requests", bytes.NewReader(body)) // #nosec G704 -- fixed IPv4 loopback and path, numeric port only
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", origin)
	req.Header.Set("X-Card-Session", token)
	resp, err := client.Do(req) // #nosec G704 -- loopback only, no proxy or redirect
	if err != nil {
		return nil, errors.New("cannot reach local card server")
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK || !json.Valid(b) {
		text := strings.TrimSpace(string(b))
		switch text {
		case "too many cards", "invalid card request", "card access denied", "answer rejected", "too many wrong card capabilities":
			return nil, errors.New(text)
		}
		// The shared-uid refusal names the risk and the fix. Pass it on if
		// it is one printable line.
		if strings.HasPrefix(text, "secret cards refused: ") && len(text) <= 1024 && !strings.ContainsFunc(text, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
			return nil, errors.New(text)
		}
		return nil, errors.New("card request failed (check card setup and session)")
	}
	return b, nil
}

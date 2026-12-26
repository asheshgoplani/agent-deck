package main

import (
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/sqliteuri"
)

// The trusted supervisor supplies the database and one-time claim ticket.
// The worker never specifies a Discord destination or gets bot credentials.
func handleChannel(profile string, args []string) {
	const usage = "Usage: agent-deck channel reply --event ID --message-file -"
	if len(args) == 0 || helpRequested(args) {
		fmt.Println(usage)
		return
	}
	fs := flag.NewFlagSet("channel reply", flag.ContinueOnError)
	event := fs.String("event", "", "claimed event ID")
	file := fs.String("message-file", "", "read the reply from stdin (-)")
	if args[0] != "reply" || fs.Parse(args[1:]) != nil || fs.NArg() != 0 || *file != "-" || *event == "" {
		fmt.Fprintln(os.Stderr, usage)
		exitCLI(2)
	}
	body, err := io.ReadAll(io.LimitReader(os.Stdin, 8001))
	if err != nil || len(body) > 8000 || !utf8.Valid(body) {
		fmt.Fprintln(os.Stderr, "invalid reply input")
		exitCLI(1)
	}
	err = queueChannelReply(os.Getenv("AGENT_DECK_CHANNEL_DB"), session.GetEffectiveProfile(profile), *event, os.Getenv("AGENT_DECK_CHANNEL_TICKET"), strings.TrimSpace(string(body)))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		exitCLI(1)
	}
	fmt.Println("queued")
}

func queueChannelReply(path, profile, event, ticket, body string) error {
	if !filepath.IsAbs(path) || profile == "" || event == "" || ticket == "" || body == "" || utf8.RuneCountInString(body) > 2000 {
		return errors.New("missing channel claim or invalid reply")
	}
	db, err := sql.Open("sqlite", sqliteuri.File(path)+"?mode=rw&_pragma=busy_timeout(5000)")
	if err != nil {
		return fmt.Errorf("opening channel queue: %w", err)
	}
	defer db.Close()
	// One statement consumes the ticket and checks the active generation.
	result, err := db.Exec(`UPDATE mail SET state='outbox',reply=?,ticket=NULL
 WHERE event=? AND ticket=? AND state='claimed' AND EXISTS
 (SELECT 1 FROM route WHERE mode IN ('lab','owner') AND profile=? AND candidate=''
 AND route.worker=mail.worker AND route.epoch=mail.epoch)`, body, event, ticket, profile)
	if err != nil {
		return fmt.Errorf("queuing channel reply: %w", err)
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return errors.New("stale or invalid channel claim")
	}
	return nil
}

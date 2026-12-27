package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/assistant"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

func runGrokBot(profile string, args []string) error {
	fs := flag.NewFlagSet("connect grok-bot", flag.ContinueOnError)
	fs.SetOutput(os.Stdout)
	issuer := fs.String("url", "", "Private HTTPS origin from Tailscale Serve (https://machine.tailnet.ts.net)")
	port := fs.Int("port", 8421, "Loopback port for MCP and OAuth only")
	scopes := fs.String("scopes", "read", "Maximum permissions: read,send,launch (never approve)")
	agents := fs.String("agents", "", "Comma-separated approved agent names for writes")
	allProjects := fs.Bool("all-projects", false, "Allow writes in all current and future local project directories (exclusive with --project)")
	var projects []string
	fs.Func("project", "Exact absolute project directory for writes (repeatable)", func(path string) error { projects = append(projects, path); return nil })
	routine := fs.String("routine-file", "", "Private JSON file with Grok Routine url and key; enables session notifications")
	fs.Usage = func() {
		fmt.Println("Usage: agent-deck connect grok-bot <serve|pair|status|revoke> [options]")
		fmt.Println()
		fmt.Println("serve   Run a dedicated loopback listener behind private Tailscale Serve.")
		fmt.Println("pair    Print the Grok Bot prompt and a separate one-time approval code.")
		fmt.Println("status  Show the saved endpoint and grant for this profile.")
		fmt.Println("revoke  Invalidate pending approvals, credentials and Routine access.")
		fmt.Println()
		fmt.Println("Serve options:")
		fs.VisitAll(func(f *flag.Flag) {
			fmt.Printf("  --%-14s %s", f.Name, f.Usage)
			if f.DefValue != "" {
				fmt.Printf(" (default %s)", f.DefValue)
			}
			fmt.Println()
		})
	}
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		fs.Usage()
		return nil
	}
	if err := fs.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() != 0 || (args[0] != "serve" && fs.NFlag() != 0) {
		return errors.New("unexpected arguments; see connect grok-bot --help")
	}
	if args[0] != "serve" && args[0] != "pair" && args[0] != "status" && args[0] != "revoke" {
		return errors.New("expected serve, pair, status or revoke")
	}
	resolved, err := session.ResolveProfileForStorage(profile)
	if err != nil {
		return fmt.Errorf("resolving profile: %w", err)
	}
	store, err := connectStore()
	if err != nil {
		return err
	}
	state := assistant.NewGrokState(store, resolved)
	switch args[0] {
	case "pair":
		p, err := state.Pair()
		if err != nil {
			return err
		}
		fmt.Printf("Profile: %s  Maximum scopes: %s\nOpen Grok Bot:\n%s\nOr paste only this prompt in Grok Bot:\n%s\n\nPrivate approval code (10 minutes; enter only on %s, never in chat):\n%s\n", resolved, assistant.ScopeList(p.Policy.Scopes), p.Link, p.Prompt, p.Policy.Issuer, p.Code)
		return nil
	case "status":
		status, err := state.Status()
		if err == nil {
			fmt.Println(status)
		}
		return err
	case "revoke":
		if err := state.Revoke(); err != nil {
			return err
		}
		fmt.Println("Grok Bot access revoked for", resolved)
		return nil
	}
	if *port < 1 || *port > 65535 {
		return errors.New("invalid loopback port")
	}
	allowed, err := assistant.ParseScopes(*scopes)
	if err != nil {
		return err
	}
	policy := assistant.GrokPolicy{Issuer: *issuer, Profile: resolved, Scopes: allowed, Projects: projects, AllProjects: *allProjects}
	if *agents != "" {
		policy.Agents = strings.Split(*agents, ",")
	}
	var hook assistant.GrokRoutine
	if *routine != "" {
		policy.Routine = true
		hook, err = assistant.LoadGrokRoutine(*routine)
		if err != nil {
			return err
		}
		if !session.GetNotificationsSettings().GetTransitionEventsEnabled() {
			return errors.New("routine needs notifications.transition_events enabled")
		}
	}
	lock, err := state.LockServer()
	if err != nil {
		return fmt.Errorf("locking Grok Bot listener for %q: %w", resolved, err)
	}
	defer lock.Release()
	listener, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(*port))
	if err != nil {
		return err
	}
	defer listener.Close()
	self, err := os.Executable()
	if err != nil {
		return err
	}
	svc := assistant.NewService(store, assistant.BinaryExecutor{Path: self}, Version)
	svc.ReadOnly = !session.GetWebMutationsEnabled()
	g, err := assistant.NewGrokServer(svc, policy)
	if err != nil {
		return err
	}
	fmt.Printf("Grok Bot listening on %s for %s/mcp (profile %s). Run connect grok-bot pair in another terminal.\n", listener.Addr(), *issuer, resolved)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return serveGrokBot(ctx, listener, g, hook)
}

func serveGrokBot(parent context.Context, listener net.Listener, g *assistant.GrokServer, hook assistant.GrokRoutine) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	srv := &http.Server{Handler: g, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 4 * time.Minute, IdleTimeout: time.Minute, MaxHeaderBytes: 32 << 10,
		BaseContext: func(net.Listener) context.Context { return ctx }}
	var workers sync.WaitGroup
	if hook.URL != "" {
		workers.Go(func() { g.Supervise(ctx, hook) })
	}
	workers.Go(func() {
		<-ctx.Done()
		shutdown, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		if err := srv.Shutdown(shutdown); err != nil {
			_ = srv.Close()
		}
	})
	err := srv.Serve(listener)
	cancel()
	workers.Wait()
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

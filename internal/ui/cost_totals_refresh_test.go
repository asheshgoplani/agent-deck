package ui

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/costs"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
	tea "github.com/charmbracelet/bubbletea"
)

// TestTick_CostTotalsDoNotBlockUpdate: with the only database connection
// taken, the cost queries cannot finish. A tick must return all the same, and
// the totals must arrive once the connection is free.
func TestTick_CostTotalsDoNotBlockUpdate(t *testing.T) {
	stubUpdateSettings(t, session.UpdateSettings{})
	h := tickHome(t)
	sdb, err := statedb.Open(filepath.Join(t.TempDir(), "costs.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sdb.Close() })
	if err := sdb.Migrate(); err != nil {
		t.Fatal(err)
	}
	store := costs.NewStore(sdb.DB())
	if err := store.WriteCostEvent(costs.CostEvent{ID: "e1", SessionID: "s1", Timestamp: time.Now(), Model: "m", CostMicrodollars: 700_000}); err != nil {
		t.Fatal(err)
	}
	h.SetCostStore(store)
	h.costRefreshTime = time.Time{}

	sdb.DB().SetMaxOpenConns(1)
	conn, err := sdb.DB().Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ticked := make(chan tea.Cmd, 1)
	go func() {
		_, cmd := h.Update(tickMsg(time.Now()))
		ticked <- cmd
	}()
	var cmd tea.Cmd
	select {
	case cmd = <-ticked:
		_ = conn.Close()
	case <-time.After(5 * time.Second):
		_ = conn.Close()
		<-ticked
		t.Fatal("the tick waited for the cost queries")
	}

	batch, ok := cmd().(tea.BatchMsg)
	if !ok {
		t.Fatal("tick returned no batch")
	}
	msgs := make(chan tea.Msg)
	running := 0
	for _, c := range batch {
		if c != nil {
			running++
			go func() { msgs <- c() }()
		}
	}
	for ; running > 0; running-- {
		msg := <-msgs
		if _, isTick := msg.(tickMsg); !isTick {
			h.Update(msg)
		}
	}
	const want = 700_000 / 7 * 30
	if got := h.costProjected.Load(); got != want {
		t.Fatalf("costProjected = %d, want %d", got, want)
	}
}

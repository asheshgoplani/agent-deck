package security

import (
	"context"
	"database/sql"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// Fail-safe rule: a line the parser is not certain sshd reads the same way
// (see authorizedKey.uncertain: among others a byte outside printable
// ASCII/space/tab, an sshd limit exceeded, options it cannot parse) makes
// the key's forced state unknown, any change to such a key alerts high
// (never info), and it never shadows later lines.
func TestUncertainLinesFailSafe(t *testing.T) {
	k := "ssh-ed25519 " + edBlob
	manyEnv := "no-pty"
	for i := 0; i < 1025; i++ {
		manyEnv += `,environment="V` + itoa(i) + `=1"`
	}
	manyOpen := "no-pty"
	for i := 0; i < 4097; i++ {
		manyOpen += `,permitopen="h:` + itoa(i%65535+1) + `"`
	}
	longHost := `no-pty,permitopen="` + strings.Repeat("a", 1025) + `:22"`
	for _, w := range []struct{ name, line string }{
		{"leading vertical tab", "\vno-pty " + k},
		{"leading form feed", "\fno-pty " + k},
		{"leading carriage return", "\rno-pty " + k},
		{"leading no-break space", " no-pty " + k},
		{"leading next line", "\u0085no-pty " + k},
		{"leading vertical tab, no options", "\v" + k},
		{"more than 1024 environment", manyEnv + " " + k},
		{"more than 4096 permitopen", manyOpen + " " + k},
		{"permit host of 1025 bytes", longHost + " " + k},
		{"unparseable options", "no-pty,bogus " + k},
	} {
		t.Run(w.name, func(t *testing.T) {
			for _, c := range []struct{ name, before, after string }{
				{"wider line added behind it", w.line, w.line + "\n" + k},
				{"restrict dropped behind it", w.line + "\n" + "restrict " + k, w.line + "\n" + k},
				{"narrowing edit behind it", w.line + "\n" + k, w.line + "\n" + "restrict " + k},
			} {
				got := upsertTwice(t, parseKeyed([]byte(c.before+"\n"), "~/.ssh/authorized_keys"), parseKeyed([]byte(c.after+"\n"), "~/.ssh/authorized_keys"))
				if len(got) != 1 || got[0].Severity != SeverityHigh {
					t.Errorf("%s: want one high alert, got %+v", c.name, got)
				}
			}
			forced := parseKeyed([]byte(`command="x" `+k+"\n"+w.line+"\n"), "~/.ssh/authorized_keys")
			if len(forced) != 1 || forced[0].Meta.ForcedCommand != nil {
				t.Errorf("forced state must be unknown with an uncertain line, got %+v", forced)
			}
		})
	}
}

func itoa(i int) string { return strconv.Itoa(i) }

// A trace.db whose obs_security_signal was created before last_run
// existed is migrated by EnsureSchema; upserts then work and keep rows.
func TestEnsureSchemaAddsLastRunToAnOldTable(t *testing.T) {
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "trace.db"))
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(`CREATE TABLE obs_security_signal (
	kind       TEXT NOT NULL,
	key        TEXT NOT NULL,
	meta_json  TEXT NOT NULL DEFAULT '{}',
	severity   TEXT NOT NULL CHECK (severity IN ('info','warn','high')),
	first_seen INTEGER NOT NULL,
	last_seen  INTEGER NOT NULL,
	PRIMARY KEY (kind, key)
);
INSERT INTO obs_security_signal VALUES ('listen_port', 'tcp4/any/22', '{}', 'high', 1, 1);`); err != nil {
		t.Fatal(err)
	}
	if err := EnsureSchema(db); err != nil {
		t.Fatalf("EnsureSchema on an old table: %v", err)
	}
	if err := EnsureSchema(db); err != nil {
		t.Fatalf("EnsureSchema again: %v", err)
	}
	fresh, err := Upsert(context.Background(), db, now, []Signal{sig(KindListenPort, "tcp4/any/22", SeverityHigh), sig(KindListenPort, "tcp4/any/80", SeverityHigh)})
	if err != nil {
		t.Fatalf("Upsert after migration: %v", err)
	}
	if len(fresh) != 1 || fresh[0].Key != "tcp4/any/80" {
		t.Fatalf("want only the new port, got %+v", fresh)
	}
}

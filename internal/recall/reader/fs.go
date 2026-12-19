package reader

import (
	"database/sql"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"

	"github.com/asheshgoplani/agent-deck/internal/sqliteuri"
)

// Every filesystem call a reader makes goes through these wrappers so a
// test can count them: the sweep's cost is "one readdir per directory, one
// lstat per file, one open per changed file", and a regression that turns
// it into per-root or per-symlink work must fail a test, not a laptop.

// FSCounts is a snapshot of the wrapper counters.
type FSCounts struct {
	ReadDir      int64
	Lstat        int64
	Stat         int64
	Open         int64
	EvalSymlinks int64
}

var fsCounts struct {
	readDir, lstat, stat, open, eval atomic.Int64
}

// FSCallCounts returns the running totals since process start.
func FSCallCounts() FSCounts {
	return FSCounts{
		ReadDir:      fsCounts.readDir.Load(),
		Lstat:        fsCounts.lstat.Load(),
		Stat:         fsCounts.stat.Load(),
		Open:         fsCounts.open.Load(),
		EvalSymlinks: fsCounts.eval.Load(),
	}
}

// Sub returns c minus o.
func (c FSCounts) Sub(o FSCounts) FSCounts {
	return FSCounts{
		ReadDir:      c.ReadDir - o.ReadDir,
		Lstat:        c.Lstat - o.Lstat,
		Stat:         c.Stat - o.Stat,
		Open:         c.Open - o.Open,
		EvalSymlinks: c.EvalSymlinks - o.EvalSymlinks,
	}
}

// Total is every counted call.
func (c FSCounts) Total() int64 {
	return c.ReadDir + c.Lstat + c.Stat + c.Open + c.EvalSymlinks
}

func fsReadDir(path string) ([]fs.DirEntry, error) {
	fsCounts.readDir.Add(1)
	return os.ReadDir(path)
}

func fsStat(path string) (fs.FileInfo, error) {
	fsCounts.stat.Add(1)
	return os.Stat(path)
}

// errNotRegular refuses a path that is not a regular file (a FIFO, a
// device, a directory): opening one could block or never end.
var errNotRegular = errors.New("recall: not a regular file")

// errOutsideConfine refuses a path that resolves outside the root's
// Confine directory.
var errOutsideConfine = errors.New("recall: path resolves outside the confined directory")

// fsOpen opens path read-only when it is a regular file. The open is
// non-blocking, so a FIFO cannot hang it, and fstat then refuses anything
// that is not a regular file.
func fsOpen(path string) (*os.File, error) {
	fsCounts.open.Add(1)
	return openRegular(path)
}

// openRegular is fsOpen without the open counter, for side files (the
// Codex title index) that are not one-open-per-changed-transcript work.
func openRegular(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if !info.Mode().IsRegular() {
		_ = f.Close()
		return nil, errNotRegular
	}
	return f, nil
}

// fsOpenIn is fsOpen for a path that must resolve inside confine ("" for
// no confinement).
func fsOpenIn(path, confine string) (*os.File, error) {
	real, err := confinedPath(path, confine)
	if err != nil {
		return nil, err
	}
	return fsOpen(real)
}

// confinedPath returns path with symlinks resolved when it lies inside
// confine (lexically after resolution), path unchanged when confine is "".
func confinedPath(path, confine string) (string, error) {
	if confine == "" {
		return path, nil
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	base, err := filepath.EvalSymlinks(confine)
	if err != nil {
		return "", err
	}
	if real != base && !strings.HasPrefix(real, base+string(os.PathSeparator)) {
		return "", errOutsideConfine
	}
	return real, nil
}

// openSQLiteReadOnly opens another program's SQLite store without writing
// to it. mode=ro alone still lets SQLite create the -wal and -shm files of
// a WAL database whose writer has closed it; so unless both already exist
// (the writer has it open) the database is opened immutable, which reads
// the main file only and creates nothing. Without a -wal file the main
// file holds every committed row.
func openSQLiteReadOnly(path, confine string) (*sql.DB, error) {
	real, err := confinedPath(path, confine)
	if err != nil {
		return nil, err
	}
	info, err := fsStat(real)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errNotRegular
	}
	dsn := sqliteuri.File(real) + "?mode=ro&_pragma=busy_timeout(2000)&_pragma=query_only(1)"
	if !sidecarExists(real+"-wal") || !sidecarExists(real+"-shm") {
		dsn += "&immutable=1"
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

func sidecarExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func fsEvalSymlinks(path string) (string, error) {
	fsCounts.eval.Add(1)
	return filepath.EvalSymlinks(path)
}

// entryInfo is DirEntry.Info(), which on the walked trees is one lstat.
func entryInfo(d fs.DirEntry) (fs.FileInfo, error) {
	fsCounts.lstat.Add(1)
	return d.Info()
}

// FileIdentity extracts (dev, ino) from a FileInfo; zero when the platform
// does not expose them.
func FileIdentity(info fs.FileInfo) (dev, ino uint64) {
	if st, ok := info.Sys().(*syscall.Stat_t); ok && st != nil {
		return uint64(st.Dev), uint64(st.Ino)
	}
	return 0, 0
}

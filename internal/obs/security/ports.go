package security

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// tcpListen is the LISTEN state in /proc/net/tcp{,6}.
const tcpListen = "0A"

// ListeningPorts returns one signal per listening TCP port: family, bind
// class (loopback, tailscale, private, any, public), port and owning
// process name when readable. The bind address itself is not returned.
// Linux reads procRoot/net/tcp and tcp6 and maps socket inodes to
// processes through procRoot/*/fd; macOS runs lsof.
func ListeningPorts(ctx context.Context, env Env) ([]Signal, error) {
	switch env.goos() {
	case "linux":
		return procListeningPorts(env.procRoot())
	case "darwin":
		out, err := env.runner().Run(ctx, "lsof", "-nP", "-iTCP", "-sTCP:LISTEN", "-Fpctn")
		if err != nil {
			return nil, fmt.Errorf("listing listening sockets: %w", err)
		}
		return parseLsof(out), nil
	default:
		return nil, errNotSupported
	}
}

type listener struct {
	family string
	addr   netip.Addr
	port   int
	inode  string
}

// errTCP6NotReadable reports a /proc/net/tcp6 that exists but cannot be
// read: the IPv4 listeners are returned, the IPv6 ones were not checked.
var errTCP6NotReadable = errors.New("/proc/net/tcp6 not readable, IPv4 listeners were checked")

// maxProcFileSize bounds one /proc file read (a var so tests can lower it).
var maxProcFileSize int64 = 64 << 20

// errProcFileTooLarge reports a /proc file past maxProcFileSize.
var errProcFileTooLarge = errors.New("proc file too large")

// readProcFile reads at most maxProcFileSize bytes of path, without
// following a final symlink and without blocking; more is an error.
func readProcFile(path string) ([]byte, error) {
	f, err := openNoFollow(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxProcFileSize+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxProcFileSize {
		return nil, errProcFileTooLarge
	}
	return data, nil
}

func procListeningPorts(procRoot string) ([]Signal, error) {
	tcp4, err := readProcFile(filepath.Join(procRoot, "net", "tcp"))
	if err != nil {
		return nil, fmt.Errorf("reading /proc/net/tcp: %w", err)
	}
	ls := parseProcNet(tcp4, "tcp4")
	// tcp6 is absent when IPv6 is disabled; that is not an error. Any other
	// read error keeps the IPv4 rows and is reported.
	var partial error
	if tcp6, err := readProcFile(filepath.Join(procRoot, "net", "tcp6")); err == nil {
		ls = append(ls, parseProcNet(tcp6, "tcp6")...)
	} else if !errors.Is(err, fs.ErrNotExist) {
		partial = errTCP6NotReadable
	}
	procs := map[string]string{}
	if len(ls) > 0 {
		procs = socketOwners(procRoot)
	}
	var signals []Signal
	seen := map[string]bool{}
	for _, l := range ls {
		s := portSignal(l.family, classifyAddr(l.addr), l.port, procs[l.inode])
		if seen[s.Key] {
			continue
		}
		seen[s.Key] = true
		signals = append(signals, s)
	}
	return signals, partial
}

func portSignal(family, class string, port int, process string) Signal {
	return Signal{
		Kind:     KindListenPort,
		Key:      family + "/" + class + "/" + strconv.Itoa(port),
		Severity: bindSeverity(class),
		Meta:     Meta{Family: family, BindClass: class, Port: port, Process: label(process)},
	}
}

// parseProcNet returns the LISTEN rows of a /proc/net/tcp{,6} table.
func parseProcNet(data []byte, family string) []listener {
	var out []listener
	// Split, not bufio.Scanner: a line past the scanner's token limit
	// would silently end the scan and drop the rows after it.
	for _, line := range strings.Split(string(data), "\n") {
		f := strings.Fields(line)
		if len(f) < 10 || f[3] != tcpListen {
			continue
		}
		hexAddr, hexPort, ok := strings.Cut(f[1], ":")
		if !ok {
			continue
		}
		addr, ok := procHexAddr(hexAddr)
		if !ok {
			continue
		}
		port, err := strconv.ParseUint(hexPort, 16, 16)
		if err != nil {
			continue
		}
		out = append(out, listener{family: family, addr: addr, port: int(port), inode: f[9]})
	}
	return out
}

// nativeLittleEndian is true on little-endian hosts (amd64, arm64, ...).
var nativeLittleEndian = binary.NativeEndian.Uint16([]byte{1, 0}) == 1

// procHexAddr decodes a /proc/net address: 4 or 16 bytes printed as
// 32-bit words in host byte order.
func procHexAddr(h string) (netip.Addr, bool) {
	b, err := hex.DecodeString(h)
	if err != nil || (len(b) != 4 && len(b) != 16) {
		return netip.Addr{}, false
	}
	// The kernel prints each 32-bit word as a native integer: the bytes are
	// reversed on little-endian hosts and already in order on big-endian.
	if nativeLittleEndian {
		for i := 0; i < len(b); i += 4 {
			b[i], b[i+1], b[i+2], b[i+3] = b[i+3], b[i+2], b[i+1], b[i]
		}
	}
	addr, ok := netip.AddrFromSlice(b)
	return addr, ok
}

// maxProcDirEntries caps each /proc listing of the socket-owner scan (the
// pid directories, and each process's fd directory). Past the cap some
// ports show no process name; nothing else depends on the scan.
var maxProcDirEntries = 32768

// socketOwners maps socket inode -> process name by walking
// procRoot/<pid>/fd. Processes it cannot read (other users without
// privileges) are skipped, so their ports show no process name.
func socketOwners(procRoot string) map[string]string {
	owners := map[string]string{}
	entries, _, err := readDirCapped(procRoot, maxProcDirEntries)
	if err != nil {
		return owners
	}
	for _, e := range entries {
		if _, err := strconv.Atoi(e.Name()); err != nil {
			continue
		}
		pidDir := filepath.Join(procRoot, e.Name())
		fds, _, err := readDirCapped(filepath.Join(pidDir, "fd"), maxProcDirEntries)
		if err != nil {
			continue
		}
		name := ""
		for _, fd := range fds {
			target, err := os.Readlink(filepath.Join(pidDir, "fd", fd.Name()))
			if err != nil {
				continue
			}
			inode, ok := socketInode(target)
			if !ok {
				continue
			}
			if _, done := owners[inode]; done {
				continue
			}
			if name == "" {
				comm, err := readProcFile(filepath.Join(pidDir, "comm"))
				if err != nil {
					break
				}
				name = strings.TrimSpace(string(comm))
			}
			owners[inode] = name
		}
	}
	return owners
}

// socketInode returns the inode of a "socket:[<digits>]" fd link target;
// anything else is not a socket.
func socketInode(target string) (string, bool) {
	inode, ok := strings.CutPrefix(target, "socket:[")
	if !ok {
		return "", false
	}
	inode, ok = strings.CutSuffix(inode, "]")
	if !ok || inode == "" {
		return "", false
	}
	for i := 0; i < len(inode); i++ {
		if inode[i] < '0' || inode[i] > '9' {
			return "", false
		}
	}
	return inode, true
}

// parseLsof parses `lsof -F pctn` output: p<pid>, c<command>, then per
// file f<fd>, t<IPv4|IPv6>, n<addr:port>.
func parseLsof(out []byte) []Signal {
	var signals []Signal
	seen := map[string]bool{}
	command, family := "", ""
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSuffix(line, "\r")
		if line == "" {
			continue
		}
		val := line[1:]
		switch line[0] {
		case 'p':
			command, family = "", ""
		case 'c':
			command = val
		case 'f':
			family = ""
		case 't':
			switch val {
			case "IPv4":
				family = "tcp4"
			case "IPv6":
				family = "tcp6"
			}
		case 'n':
			host, portStr, ok := cutHostPort(val)
			if !ok {
				continue
			}
			// Decimal 0..65535 only: Atoi would take "-1", "+22" or "70000".
			p, err := strconv.ParseUint(portStr, 10, 16)
			if err != nil || portStr[0] == '+' {
				continue
			}
			port := int(p)
			class, fam := ClassAny, family
			if host != "*" {
				addr, err := netip.ParseAddr(strings.Trim(host, "[]"))
				if err != nil {
					continue
				}
				class = classifyAddr(addr)
				if fam == "" {
					fam = "tcp4"
					if addr.Is6() && !addr.Is4In6() {
						fam = "tcp6"
					}
				}
			}
			if fam == "" {
				fam = "tcp4"
			}
			s := portSignal(fam, class, port, command)
			if !seen[s.Key] {
				seen[s.Key] = true
				signals = append(signals, s)
			}
		}
	}
	return signals
}

func cutHostPort(s string) (string, string, bool) {
	i := strings.LastIndex(s, ":")
	if i <= 0 || i == len(s)-1 {
		return "", "", false
	}
	return s[:i], s[i+1:], true
}

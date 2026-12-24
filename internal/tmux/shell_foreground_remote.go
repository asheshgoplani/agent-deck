package tmux

import (
	"slices"
	"strings"
)

// flagSpec is what must be known of a command's options to find the first
// word after them: which take a value, which do not. Long ones are listed
// without dashes, short ones as letters.
type flagSpec struct {
	values, switches         []string
	shortValues, shortSwitch string
}

var (
	containerFlags = flagSpec{
		values:      strings.Fields("config connection context host log-level tlscacert tlscert tlskey namespace address"),
		switches:    strings.Fields("debug tls tlsverify remote"),
		shortValues: "cHln", shortSwitch: "D",
	}
	containerExecFlags = flagSpec{
		values:      strings.Fields("detach-keys env env-file user workdir"),
		switches:    strings.Fields("detach interactive privileged tty"),
		shortValues: "euw", shortSwitch: "dit",
	}
	containerRunFlags = flagSpec{
		values: strings.Fields(`add-host annotation attach cap-add cap-drop cgroup-parent cgroupns cidfile cpu-period cpu-quota
			cpu-shares cpus cpuset-cpus cpuset-mems detach-keys device dns dns-option dns-search domainname entrypoint env
			env-file expose gpus group-add hostname ip ip6 ipc label label-file link log-driver log-opt mac-address memory
			memory-reservation memory-swap mount name network network-alias pid pids-limit platform publish pull restart
			runtime security-opt shm-size stop-signal stop-timeout storage-opt sysctl tmpfs ulimit user userns uts volume
			volumes-from workdir`),
		switches:    strings.Fields("detach init interactive privileged publish-all quiet read-only rm sig-proxy tty"),
		shortValues: "acehlmpuvw", shortSwitch: "diPqt",
	}
	sshFlags = flagSpec{shortValues: "BbcDEeFIiJLlmOoPpQRSWw", shortSwitch: "46AaCfGgKkMNnqsTtVvXxYy"}
)

// rest skips the options at the start of args. ended reports a "--". ok is
// false when an option is not known: what follows it may be its value.
// entrypoint is the value of --entrypoint.
func (f flagSpec) rest(args []string) (rest []string, entrypoint string, ended, ok bool) {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			return args[i+1:], entrypoint, true, true
		}
		if len(arg) < 2 || arg[0] != '-' {
			return args[i:], entrypoint, false, true
		}
		if long, isLong := strings.CutPrefix(arg, "--"); isLong {
			name, value, attached := strings.Cut(long, "=")
			switch {
			case slices.Contains(f.values, name):
				if !attached {
					if i++; i >= len(args) {
						return nil, "", false, false
					}
					value = args[i]
				}
				if name == "entrypoint" {
					entrypoint = value
				}
			case !slices.Contains(f.switches, name):
				return nil, "", false, false
			}
			continue
		}
		for j := 1; j < len(arg); j++ {
			if strings.IndexByte(f.shortValues, arg[j]) >= 0 {
				if j == len(arg)-1 {
					i++ // the value is the next word
				}
				break
			}
			if strings.IndexByte(f.shortSwitch, arg[j]) < 0 {
				return nil, "", false, false
			}
		}
	}
	return nil, entrypoint, false, true
}

// remoteRunner: args is a container tool or ssh. Its own name says nothing
// about what runs, also when a custom tool's command starts with it.
func remoteRunner(args []string) bool {
	switch programName(args[0]) {
	case "docker", "podman", "nerdctl", "kubectl", "ssh", "mosh":
		return true
	}
	return false
}

// remoteCommand is the command that args, a container tool or ssh, runs in
// the container or on the host. It is nil when there is none or when it
// cannot be told; a container, pod, host or user name is never part of it.
func remoteCommand(args []string) []string {
	if len(args) < 2 {
		return nil
	}
	switch programName(args[0]) {
	case "docker", "podman", "nerdctl":
		return containerCommand(args[1:])
	case "kubectl":
		end := slices.Index(args, "--")
		if end < 0 || !slices.Contains(args[1:end], "exec") {
			return nil
		}
		return innerCommand(args[end+1:])
	case "ssh":
		rest, _, ended, ok := sshFlags.rest(args[1:])
		if !ok || len(rest) < 2 {
			return nil
		}
		// Options may also follow the host.
		if rest = rest[1:]; !ended {
			if rest, _, _, ok = sshFlags.rest(rest); !ok {
				return nil
			}
		}
		// A shell on the host reads these words as one line.
		for _, word := range rest {
			if !plainWord(word) {
				return nil
			}
		}
		return innerCommand(rest)
	}
	return nil
}

func containerCommand(args []string) []string {
	rest, _, _, ok := containerFlags.rest(args)
	if ok && len(rest) > 0 && rest[0] == "container" {
		rest = rest[1:]
	}
	if !ok || len(rest) == 0 {
		return nil
	}
	flags := containerExecFlags
	switch rest[0] {
	case "exec":
	case "run":
		flags = containerRunFlags
	default:
		return nil
	}
	rest, entrypoint, _, ok := flags.rest(rest[1:])
	if !ok || len(rest) == 0 {
		return nil
	}
	if entrypoint != "" {
		return innerCommand([]string{entrypoint})
	}
	return innerCommand(rest[1:]) // after the container or image
}

// innerCommand looks through `sh -c PROGRAM`. A longer script is not judged.
func innerCommand(args []string) []string {
	if len(args) == 0 || !promptShells[programName(args[0])] {
		return args
	}
	for i := 1; i+1 < len(args) && strings.HasPrefix(args[i], "-") && !strings.HasPrefix(args[i], "--"); i++ {
		if strings.HasSuffix(args[i], "c") {
			if plainWord(args[i+1]) {
				return args[i+1 : i+2]
			}
			break
		}
	}
	return nil
}

// plainWord: a shell takes word as it is, as one word.
func plainWord(word string) bool {
	return word != "" && !strings.ContainsAny(word, " \t\r\n;&|<>()`$\"'\\*?[]{}!#")
}

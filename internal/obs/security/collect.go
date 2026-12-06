package security

import (
	"context"
	"errors"
)

// Probe names in Report.Probes.
const (
	probeLogins         = "logins"
	probeFailedLogins   = "failed_logins"
	probeAuthorizedKeys = "authorized_keys"
	probeListenPorts    = "listen_ports"
	probeSecretFiles    = "secret_files"
)

// reasonNoDigestKey is the authorized_keys probe reason when the keys were
// listed but option values not compared.
const reasonNoDigestKey = "option values not compared: no digest key"

// Collect runs every probe and returns their signals plus one status per
// probe. A probe that fails is reported unavailable with a fixed reason;
// its error text (which may quote command output) is dropped.
func Collect(ctx context.Context, env Env) Report {
	rep := Report{Signals: []Signal{}}
	add := func(name string, sigs []Signal, err error, unavailable string) {
		st := ProbeStatus{Name: name, Status: ProbeOK}
		switch {
		case errors.Is(err, errNotSupported):
			st = ProbeStatus{Name: name, Status: ProbeSkipped, Reason: "not collected on this OS"}
		case err != nil:
			st = ProbeStatus{Name: name, Status: ProbeUnavailable, Reason: unavailable}
		}
		rep.Probes = append(rep.Probes, st)
		rep.Signals = append(rep.Signals, sigs...)
	}

	sigs, err := Logins(ctx, env)
	add(probeLogins, sigs, err, "login history not readable")

	sigs, count, err := FailedLogins(ctx, env)
	rep.FailedLogins = count
	add(probeFailedLogins, sigs, err, "sshd journal not readable")

	sigs, err = ListeningPorts(ctx, env)
	reason := "socket table not readable"
	if errors.Is(err, errTCP6NotReadable) {
		reason = "IPv6 socket table not readable, IPv4 was checked"
	}
	add(probeListenPorts, sigs, err, reason)

	if env.Home == "" {
		for _, name := range []string{probeAuthorizedKeys, probeSecretFiles} {
			rep.Probes = append(rep.Probes, ProbeStatus{Name: name, Status: ProbeSkipped, Reason: "no home directory"})
		}
		return rep
	}
	sigs, err = AuthorizedKeys(env)
	reason = "authorized_keys not readable"
	switch {
	case errors.Is(err, errAuthorizedKeysTooLarge):
		reason = "authorized_keys larger than 1 MiB, the rest was not checked"
	case errors.Is(err, errAuthorizedKeysOutsideHome):
		reason = "authorized_keys links outside home, it was not checked"
	case errors.Is(err, errNoDigestKey):
		reason = reasonNoDigestKey
	}
	add(probeAuthorizedKeys, sigs, err, reason)
	sigs, err = SecretFiles(env)
	reason = "secret files not readable"
	if errors.Is(err, errSecretFilesIncomplete) {
		reason = "some secret files not readable or a directory too large, the rest was checked"
	}
	add(probeSecretFiles, sigs, err, reason)
	return rep
}

package session

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"al.essio.dev/pkg/shellescape"

	"github.com/asheshgoplani/agent-deck/internal/childenv"
	"github.com/asheshgoplani/agent-deck/internal/logging"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// A pane starts with the tmux server's environment, and that is whatever the
// first process on the socket had: the user's shell, or another session. This
// file decides which of those values the next launch must not see: those that
// one of agent-deck's sessions or services left there. What the user's own
// shell exported stays, except Telegram's. They are
// removed from the pane's process before any shell or profile runs
// (tmux.Session.DropInherited), so everything set for this launch still
// applies: profile files under launch_shell, env_files, init_script, group,
// conductor and account config, and restart --env.

// sessionOwnedEnv are set by agent-deck for one session or mark one Claude
// job. An inherited value is always another session's.
var sessionOwnedEnv = []string{"AGENTDECK_INSTANCE_ID", IdentityFileEnv, LaunchTokenEnv, childenv.ClaudeJobDirVar}

// accountEnv select the account an agent runs on. An inherited value may also
// be the user's own; accountEnvIsLeftover tells the two apart.
var accountEnv = []string{"CLAUDE_CONFIG_DIR", "CLAUDE_SECURESTORAGE_CONFIG_DIR", "AGENTDECK_ACCOUNT"}

// dropInheritedEnv prepares the tmux session for its next Start or
// RespawnPane: which inherited variables to remove, and what to say in the
// pane about those it cannot judge.
func (i *Instance) dropInheritedEnv() {
	if i.tmuxSession == nil {
		return
	}
	i.tmuxSession.DropInherited, i.tmuxSession.InheritNotice = nil, ""
	if i.Tool == "shell" && !i.SubcommandPassthrough {
		return // the user's own shell or command, not an agent
	}
	var notices []string
	if inherited, _, err := tmux.ServerEnvironment(i.tmuxSession.SocketName); err == nil {
		i.tmuxSession.DropInherited, notices = i.judgeInheritedEnv(inherited, childenv.Current())
	} else {
		// What the server holds is unknown: remove what may not be there.
		sessionLog.Warn("tmux_server_env_unreadable", slog.String("instance_id", i.ID), slog.String("error", err.Error()))
		i.tmuxSession.DropInherited = i.dropWithoutServerEnv()
		notices = append(notices, "tmux did not say what its environment holds, so channel variables of other sessions are not passed on, including any your own shell exported.")
	}
	if len(notices) > 0 {
		i.tmuxSession.InheritNotice = paneNotice(notices)
		for _, n := range notices {
			sessionLog.Warn("inherited_channel_env", slog.String("instance_id", i.ID), slog.String("notice", logging.SanitizeValue(n)))
		}
	}
}

// maxPaneNotice bounds what the pane says about inherited variables: it is
// part of the command tmux gets, and tmux refuses one over 16 KiB.
const maxPaneNotice = 2048

// paneNotice joins notices for the pane. Those that do not fit are counted.
func paneNotice(notices []string) string {
	const prefix = "agent-deck: WARNING: "
	var out strings.Builder
	for k, n := range notices {
		if out.Len()+len(prefix)+len(n) > maxPaneNotice {
			fmt.Fprintf(&out, "%s%d more variables like this; `agent-deck doctor` and `agent-deck session show` list them all.", prefix, len(notices)-k)
			return out.String()
		}
		out.WriteString(prefix + n + "\n")
	}
	return strings.TrimSuffix(out.String(), "\n")
}

// judgeInheritedEnv returns the names of inherited to remove for this session
// and the notices for its pane. own is agent-deck's own environment. Values
// never leave this function.
func (i *Instance) judgeInheritedEnv(inherited, own map[string]string) (drop, notices []string) {
	leftover := childenv.Leftover(inherited)
	for name := range i.tmuxSession.OwnEnvironment() {
		delete(inherited, name) // set for this tmux session, so not inherited
	}
	for name := range inherited {
		if !IsValidEnvKey(name) {
			continue
		}
		if c, ok := childenv.ChannelOf(name); ok {
			dropIt, notice := i.judgeChannelVar(c, name, leftover, own[name] == inherited[name] && childenv.SetForThisRun(name))
			if dropIt {
				drop = append(drop, name)
			}
			if notice != "" {
				notices = append(notices, notice)
			}
		}
	}
	for _, name := range sessionOwnedEnv {
		if _, ok := inherited[name]; ok {
			drop = append(drop, name)
		}
	}
	for _, name := range accountEnv {
		if v, ok := inherited[name]; ok && accountEnvIsLeftover(name, v, leftover, own) {
			drop = append(drop, name)
		}
	}
	sort.Strings(drop)
	sort.Strings(notices)
	return drop, notices
}

// dropWithoutServerEnv is judgeInheritedEnv for a server that did not answer.
func (i *Instance) dropWithoutServerEnv() []string {
	drop := append([]string(nil), sessionOwnedEnv...)
	for _, c := range childenv.Channels {
		if !i.ownsChannel(c) || i.hasOwnChannelSetting(c) {
			drop = append(drop, c.Known...)
		}
	}
	return drop
}

// accountEnvIsLeftover reports whether the server's value of an account
// variable was left there by another session. It is when a session or service
// of ours handed the server its environment (childenv.Leftover) and this agent-deck process
// does not carry the same value itself. A server started from the user's own
// shell has no such marker, so a config dir exported there keeps working. A
// value set for this launch is not judged here at all: agent-deck exports it
// after this step.
func accountEnvIsLeftover(name, value string, leftover bool, own map[string]string) bool {
	if name == "CLAUDE_CONFIG_DIR" && pathUnderWorkerScratch(ExpandPath(value)) {
		return true // another worker's scratch dir, never a user's choice
	}
	return leftover && own[name] != value
}

// ownsChannel reports whether the session may use channel c's inherited
// variables: a conductor, a session with that channel in Channels, or (for
// Telegram) --inherit-telegram-env. For Telegram these are the exceptions of
// telegramStateDirStripExpr.
func (i *Instance) ownsChannel(c childenv.Channel) bool {
	if c.Name == "telegram" && i.InheritTelegramEnv {
		return true
	}
	if conductorNameFromInstance(i) != "" {
		return true
	}
	for _, ch := range i.Channels {
		if strings.HasPrefix(ch, "plugin:"+c.Name+"@") {
			return true
		}
	}
	return false
}

// judgeChannelVar decides about one inherited variable of channel c.
// leftover: a session or service of ours left the environment it is in.
// setForThisRun: the user gave it to this very launch.
func (i *Instance) judgeChannelVar(c childenv.Channel, name string, leftover, setForThisRun bool) (drop bool, notice string) {
	if !i.ownsChannel(c) {
		// Without a sign of agent-deck the user's own shell exported it, and
		// `doctor` names it (UserChannelExports). Two clients on one Telegram
		// bot break it, so Telegram's always go.
		return c.Name == "telegram" || leftover && !setForThisRun, ""
	}
	if c.Name == "telegram" && i.InheritTelegramEnv {
		return false, ""
	}
	conductor := conductorNameFromInstance(i)
	config, _ := LoadUserConfig()
	if _, ok := i.configuredChannelStateDir(config, conductor, name); ok {
		return false, "" // its own config sets it after this step
	}
	dir, own := i.ownChannelStateDir(config, conductor, c)
	if own && channelStateHasVar(dir, name) {
		// The plugins prefer the environment over the state dir's .env, so
		// an inherited token would win over this session's own.
		return true, ""
	}
	if own && c.Known[0] == name {
		return false, "" // exported by conductorChannelStateEnv
	}
	where := i.channelSettingPlace(conductor)
	if leftover && !setForThisRun && !own && channelStateHasVar(i.defaultChannelStateDir(c), name) {
		return true, "" // the plugin reads this session's own there
	}
	if leftover && !setForThisRun && i.hasOwnChannelSetting(c) {
		return true, name + " was left in the tmux server by another agent-deck session or service. It is not passed on, because this session has its own " + c.Name + " settings. If it needs " + name + " too, set it " + where + "."
	}
	if !leftover {
		return false, name + " comes only from the tmux server's environment, where your own shell put it. Set it " + where + ", or the " + c.Name + " channel stops when the tmux server is restarted."
	}
	return false, name + " comes only from the tmux server's environment and may be another session's. This session still gets it, but the next version of agent-deck no longer passes on another session's value, and the " + c.Name + " channel would then go silent. Set it now " + where + "."
}

// channelSettingPlace is where this session's channel variables belong.
func (i *Instance) channelSettingPlace(conductor string) string {
	path, err := GetUserConfigPath()
	if err != nil {
		path = UserConfigFileName
	}
	section := fmt.Sprintf("[groups.%q.claude.env]", i.GroupPath)
	if conductor != "" {
		section = "[conductors." + conductor + ".claude.env]"
	}
	return "under " + section + " in " + path
}

// hasOwnChannelSetting reports whether this session's own setup gives it
// channel c: one of its variables is configured, or the folder its plugin will
// read has a token. Another session's values then never mix with its own.
func (i *Instance) hasOwnChannelSetting(c childenv.Channel) bool {
	if c.Name == "telegram" && i.InheritTelegramEnv {
		return false
	}
	conductor := conductorNameFromInstance(i)
	config, _ := LoadUserConfig()
	dir, own := i.ownChannelStateDir(config, conductor, c)
	if !own {
		dir = i.defaultChannelStateDir(c)
	}
	for _, name := range c.Known {
		if _, ok := i.configuredChannelStateDir(config, conductor, name); ok || channelStateHasVar(dir, name) {
			return true
		}
	}
	return false
}

// ownChannelStateDir returns the state dir c's plugin will use because of this
// session's own setup: configured, or the conductor's folder that
// conductorChannelStateEnv exports.
func (i *Instance) ownChannelStateDir(config *UserConfig, conductor string, c childenv.Channel) (string, bool) {
	envVar, ok := channelStateEnvVars[c.Name]
	if !ok {
		return "", false
	}
	if dir, ok := i.configuredChannelStateDir(config, conductor, envVar); ok {
		return dir, true
	}
	if conductor == "" || !channelStateAutoPoint[c.Name] || !instInvokesClaudeBinary(i) {
		return "", false
	}
	for _, plugin := range channelPlugins(i) {
		if anchor := conductorChannelAnchor(conductor, plugin); plugin == c.Name && channelAnchorPresent(anchor) {
			return anchor, true
		}
	}
	return "", false
}

// defaultChannelStateDir returns the folder c's plugin reads when no state dir
// variable is set, or "". Telegram's follows CLAUDE_CONFIG_DIR and Discord's
// does not. The other channels keep no token in a folder.
func (i *Instance) defaultChannelStateDir(c childenv.Channel) string {
	if !instInvokesClaudeBinary(i) {
		return ""
	}
	switch c.Name {
	case "telegram":
		return filepath.Join(ExpandPath(GetClaudeConfigDirForInstance(i)), "channels", c.Name)
	case "discord":
		return filepath.Join(ExpandPath("~/.claude"), "channels", c.Name)
	}
	return ""
}

// channelStateHasVar reports whether dir/.env, the file the channel plugins
// load, gives name a value.
func channelStateHasVar(dir, name string) bool {
	if dir == "" {
		return false
	}
	data, err := os.ReadFile(filepath.Join(dir, ".env")) // #nosec G304 -- the session's own channel state dir from operator config
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(data), "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), name+"="); ok && strings.TrimSpace(v) != "" {
			return true
		}
	}
	return false
}

// InheritedChannelWarnings returns one line per channel variable this session
// has only because the tmux server carries it, for `session show`,
// `conductor status` and `doctor`.
func (i *Instance) InheritedChannelWarnings() []string {
	if i == nil {
		return nil
	}
	socket := ""
	if i.tmuxSession != nil {
		socket = i.tmuxSession.SocketName
	}
	inherited, running, err := tmux.ServerEnvironment(socket)
	if err != nil || !running {
		return nil
	}
	leftover := childenv.Leftover(inherited)
	for name := range i.tmuxSession.OwnEnvironment() {
		delete(inherited, name)
	}
	var out []string
	for name := range inherited {
		if c, ok := childenv.ChannelOf(name); ok && IsValidEnvKey(name) && i.ownsChannel(c) {
			if _, notice := i.judgeChannelVar(c, name, leftover, false); notice != "" {
				out = append(out, notice)
			}
		}
	}
	sort.Strings(out)
	return out
}

// ConductorInheritedChannelWarnings is InheritedChannelWarnings for every
// conductor on this machine, prefixed with its name, for `doctor`.
func ConductorInheritedChannelWarnings() []string {
	conductors, err := ListConductors()
	if err != nil {
		return nil
	}
	var out []string
	for _, meta := range conductors {
		dir, err := ConductorNameDir(meta.Name)
		if err != nil {
			continue
		}
		inst := NewInstanceWithGroupAndTool(ConductorSessionTitle(meta.Name), dir, "conductor", "claude")
		inst.IsConductor = true
		// Any channel it has a folder for counts as set up.
		for plugin := range channelStateEnvVars {
			inst.Channels = append(inst.Channels, "plugin:"+plugin+"@claude-plugins-official")
		}
		for _, w := range inst.InheritedChannelWarnings() {
			out = append(out, "conductor "+meta.Name+": "+w)
		}
	}
	return out
}

// UserChannelExports returns one line per channel variable that the user's own
// shell gave the tmux server, so that every session gets it. It is empty for a
// server that agent-deck's sessions or services started. For `doctor`.
func UserChannelExports() []string {
	socket := GetTmuxSettings().GetSocketName()
	inherited, running, err := tmux.ServerEnvironment(socket)
	if err != nil || !running || childenv.Leftover(inherited) {
		return nil
	}
	cmd := "tmux "
	if socket != "" {
		cmd += "-L " + shellescape.Quote(socket) + " "
	}
	var out []string
	for name := range inherited {
		if c, ok := childenv.ChannelOf(name); ok && c.Name != "telegram" && IsValidEnvKey(name) {
			out = append(out, name+" comes from the shell that started tmux, so every session gets it. To limit it, run `"+cmd+"set-environment -gu "+name+"` and set it only where it is needed ([groups.<name>.claude.env] or [conductors.<name>.claude.env]).")
		}
	}
	sort.Strings(out)
	return out
}

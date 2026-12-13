// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

// Package store holds the session tree (groups and sessions) and persists it
// as plain JSON. Secrets never live here: they are kept in the encrypted
// vault and referenced by key.
package store

import (
	"strconv"
	"time"

	"github.com/yacm-app/yacm/internal/jsonx"
)

// Protocol is the transport a session uses.
type Protocol string

const (
	ProtoSSH    Protocol = "ssh"
	ProtoTelnet Protocol = "telnet"
	ProtoSerial Protocol = "serial"
	// ProtoLocal runs a program on this computer: a shell, or a shell in a
	// container (docker exec, kubectl exec). Settings in Session.Local.
	ProtoLocal Protocol = "local"
	// ProtoIPMI is a server console through IPMI Serial-over-LAN (iDRAC,
	// iLO, any IPMI 2.0 BMC). Settings in Session.IPMI.
	ProtoIPMI Protocol = "ipmi"
	// ProtoVNC is a remote desktop through VNC (RFB). Settings in
	// Session.VNC.
	ProtoVNC Protocol = "vnc"
	// ProtoRDP is a Windows remote desktop (RDP). Settings in Session.RDP.
	ProtoRDP Protocol = "rdp"
	// ProtoWeb is the web page of a device in a tab. Settings in
	// Session.Web.
	ProtoWeb Protocol = "web"
)

// AuthMethod is how an SSH session authenticates.
type AuthMethod string

const (
	AuthPassword  AuthMethod = "password"  // password / keyboard-interactive
	AuthPublicKey AuthMethod = "publickey" // private key file (+ optional OpenSSH certificate)
	AuthAgent     AuthMethod = "agent"     // ssh-agent / Windows OpenSSH agent
	AuthAsk       AuthMethod = "ask"       // nothing stored, prompt at connect
)

// AlgoProfile selects which SSH algorithms are offered.
type AlgoProfile string

const (
	// AlgoSecure offers only algorithms without known weaknesses
	// (incl. post-quantum mlkem768x25519-sha256). Default for new sessions.
	AlgoSecure AlgoProfile = "secure"
	// AlgoCompatible adds SHA-1 based kex/host keys (ssh-rsa, dh-group14-sha1).
	AlgoCompatible AlgoProfile = "compatible"
	// AlgoLegacy also enables CBC/3DES ciphers and dh-group1 for very old gear.
	AlgoLegacy AlgoProfile = "legacy"
)

// Node is one entry in the tree: either a group or a session.
type Node struct {
	ID          string `json:"id"`
	ParentID    string `json:"parentId"` // "" = root
	IsGroup     bool   `json:"isGroup"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Order       int    `json:"order"`
	Expanded    bool   `json:"expanded,omitempty"`
	// Color marks the tab and tree row ("red", "green", ...). Empty inherits
	// the nearest group colour; "none" stops inheritance.
	Color    string         `json:"color,omitempty"`
	Session  *Session       `json:"session,omitempty"`
	Defaults *GroupDefaults `json:"defaults,omitempty"` // groups only
	// SortBy keeps a group's contents sorted (groups only); nil = the order
	// you arranged. Older versions keep it and show the stored order.
	SortBy *FolderSort `json:"sortBy,omitempty"`
	// NetBox ties a group to the NetBox query its sessions came from, so it
	// can be synchronised (groups only; changed through SetNetBoxLink).
	NetBox *NetBoxLink `json:"netbox,omitempty"`
	// AIAccess is what an AI assistant (the MCP connector, the chat, an
	// agent) may do in a session, or in the sessions of a group: ""
	// inherits from the parent, "none", "read" (show commands from a list)
	// or "approve" (other commands after you approve them). The top
	// inherits "none". Never set from someone else's file.
	AIAccess string    `json:"aiAccess,omitempty"`
	Updated  time.Time `json:"updated"`
	// Library is set (at run time only) on nodes that come from a team
	// library; such nodes are read-only and never saved with your sessions.
	Library string `json:"library,omitempty"`

	// Extra keeps members written by a newer YACM (see internal/jsonx).
	Extra jsonx.Unknown `json:"-"`
}

// FolderSort is how a group (folder) keeps its contents sorted.
type FolderSort struct {
	// Key: "name", "name-desc", "address", "type", "recent" (opened last
	// first), "count" (subfolders with the most sessions first) or "manual"
	// (your own order, also when a parent sorts its subfolders).
	Key string `json:"key"`
	// Subfolders: subfolders without their own sort follow this one.
	Subfolders bool `json:"subfolders,omitempty"`

	// Extra keeps members written by a newer YACM (see internal/jsonx).
	Extra jsonx.Unknown `json:"-"`
}

// NetBoxLink is the NetBox query a group's sessions come from. The API
// token is not here: it stays in the vault.
type NetBoxLink struct {
	URL         string    `json:"url"`
	Site        string    `json:"site,omitempty"`
	Role        string    `json:"role,omitempty"`
	Tag         string    `json:"tag,omitempty"`
	Status      string    `json:"status,omitempty"`
	IncludeVMs  bool      `json:"includeVms,omitempty"`
	InsecureTLS bool      `json:"insecureTls,omitempty"`
	GroupBy     string    `json:"groupBy,omitempty"`  // site, site-role, none
	Protocol    Protocol  `json:"protocol,omitempty"` // of new sessions
	Port        int       `json:"port,omitempty"`
	User        string    `json:"user,omitempty"` // of new sessions
	Synced      time.Time `json:"synced,omitempty"`

	// Extra keeps members written by a newer YACM (see internal/jsonx).
	Extra jsonx.Unknown `json:"-"`
}

// NotInNetBox is the tag a synchronisation puts on sessions whose device
// is no longer in NetBox.
const NotInNetBox = "Not in NetBox"

// SortKeys are the known FolderSort keys.
var SortKeys = map[string]bool{"name": true, "name-desc": true, "address": true, "type": true, "recent": true, "count": true, "manual": true}

// Inherit is the value of a session field that takes the setting from the
// nearest group that defines it.
const Inherit = "inherit"

// GroupDefaults are settings that sessions in a group (and its subgroups)
// can inherit. Empty fields define nothing.
type GroupDefaults struct {
	CredentialID string      `json:"credentialId,omitempty"`
	JumpVia      string      `json:"jumpVia,omitempty"` // ID of an SSH session used as jump host
	Algorithms   AlgoProfile `json:"algorithms,omitempty"`
	AntiIdle     int         `json:"antiIdle,omitempty"`     // seconds; 0 = not set here, -1 = off
	AntiIdleText string      `json:"antiIdleText,omitempty"` // text sent by anti-idle; empty = not set here
	// Terminal colours for the group's sessions (see Session.TermText).
	TermText       string `json:"termText,omitempty"`
	TermBackground string `json:"termBackground,omitempty"`
	// LogName is a log file name template for the group's sessions (used
	// when Settings allow groups their own template).
	LogName string `json:"logName,omitempty"`
	// AskTicket: ask for a change/ticket number when its sessions connect
	// with logging on (when Settings ask "only in groups that want it").
	AskTicket bool `json:"askTicket,omitempty"`
	// Proxy reaches the first hop of the group's SSH and telnet sessions
	// (the device or its first SSH jump host) through an outbound SOCKS5 or
	// HTTP proxy.
	Proxy *Proxy `json:"proxy,omitempty"`

	// Extra keeps members written by a newer YACM (see internal/jsonx).
	Extra jsonx.Unknown `json:"-"`
}

// IsEmpty reports whether the defaults define nothing.
func (d *GroupDefaults) IsEmpty() bool {
	return d == nil || (d.CredentialID == "" && d.JumpVia == "" && d.Algorithms == "" && d.AntiIdle == 0 && d.AntiIdleText == "" &&
		d.TermText == "" && d.TermBackground == "" && d.LogName == "" && !d.AskTicket && d.Proxy == nil)
}

// DefaultAntiIdleText is sent when nothing else is set: a comment line on
// Cisco IOS, IOS XE, NX-OS and ASA, so it changes nothing on the device.
const DefaultAntiIdleText = "!"

// Credential is a reusable login: sessions refer to it by ID, so changing
// the password here changes it for all of them. Secrets live in the vault
// under SecretCredPassword / SecretCredPassphrase.
type Credential struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	Description string     `json:"description,omitempty"`
	User        string     `json:"user"`
	Auth        AuthMethod `json:"auth"` // for SSH; telnet and serial use the password through <PASS>
	KeyPath     string     `json:"keyPath,omitempty"`
	CertPath    string     `json:"certPath,omitempty"`
	// Source: the password comes from a password manager instead of the
	// YACM vault (nil = the vault).
	Source  *SecretSource `json:"source,omitempty"`
	Updated time.Time     `json:"updated"`

	// Extra keeps members written by a newer YACM (see internal/jsonx).
	Extra jsonx.Unknown `json:"-"`
}

// SecretSource names a password in a password manager.
type SecretSource struct {
	Kind string `json:"kind"` // "keepass" or "bitwarden"
	// Ref: KeePass entry (Group/Title, a title, or its UUID); Bitwarden
	// item (its name or ID).
	Ref string `json:"ref"`

	// Extra keeps members written by a newer YACM (see internal/jsonx).
	Extra jsonx.Unknown `json:"-"`
}

// HighlightRule colours matching text in terminal output.
type HighlightRule struct {
	ID         string `json:"id"`
	Enabled    bool   `json:"enabled"`
	Pattern    string `json:"pattern"` // JavaScript-compatible regular expression
	Color      string `json:"color"`   // red, green, yellow, blue, magenta, cyan (bright- prefix allowed)
	Bold       bool   `json:"bold"`
	Background bool   `json:"background"` // colour the background instead of the text
	IgnoreCase bool   `json:"ignoreCase"`
	// Alert: a match in a session you are not looking at marks its tab and
	// shows a message (Settings > Highlighting).
	Alert bool `json:"alert,omitempty"`

	// Extra keeps members written by a newer YACM (see internal/jsonx).
	Extra jsonx.Unknown `json:"-"`
}

// Snippet is a command in the global command library. {name} placeholders
// are asked for when it is sent.
type Snippet struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Folder string `json:"folder,omitempty"`
	Text   string `json:"text"`
	Return bool   `json:"return"`

	// Extra keeps members written by a newer YACM (see internal/jsonx).
	Extra jsonx.Unknown `json:"-"`
}

// JumpHost is one hop of a ProxyJump chain.
type JumpHost struct {
	Host         string     `json:"host"`
	Port         int        `json:"port"`
	User         string     `json:"user"`
	Auth         AuthMethod `json:"auth"`
	KeyPath      string     `json:"keyPath,omitempty"`
	CredentialID string     `json:"credentialId,omitempty"` // login from a credential profile

	// Extra keeps members written by a newer YACM (see internal/jsonx).
	Extra jsonx.Unknown `json:"-"`
}

// ExpectRule waits for Expect (a regular expression) in the output and then
// sends Send. Rules run in order once after the session is up.
type ExpectRule struct {
	ID      string `json:"id"`
	Active  bool   `json:"active"`
	Expect  string `json:"expect"`
	Send    string `json:"send,omitempty"` // empty when Hidden: value is in the vault
	Hidden  bool   `json:"hidden"`
	Return  bool   `json:"return"`  // append Enter after Send
	Timeout int    `json:"timeout"` // seconds, 0 = session default
	OnFail  string `json:"onFail"`  // "continue" or "stop"

	// Extra keeps members written by a newer YACM (see internal/jsonx).
	Extra jsonx.Unknown `json:"-"`
}

// LocalCommand runs on this computer before connecting or after disconnect.
type LocalCommand struct {
	Command string `json:"command"`
	Confirm bool   `json:"confirm"` // ask before running

	// Extra keeps members written by a newer YACM (see internal/jsonx).
	Extra jsonx.Unknown `json:"-"`
}

// Macro is a saved snippet that can be sent to the session from the UI.
type Macro struct {
	Name   string `json:"name"`
	Text   string `json:"text"`
	Return bool   `json:"return"`

	// Extra keeps members written by a newer YACM (see internal/jsonx).
	Extra jsonx.Unknown `json:"-"`
}

// Tunnel is an SSH port forward of a session (see internal/tunnel): Local
// (-L) listens here, Remote (-R) on the SSH server, Dynamic (-D) is a
// SOCKS / HTTP proxy here. It starts when the session connects unless Off.
type Tunnel struct {
	ID       string `json:"id"`
	Type     string `json:"type"` // local, remote, dynamic
	Name     string `json:"name,omitempty"`
	Bind     string `json:"bind,omitempty"` // listen address; "" = 127.0.0.1
	Port     int    `json:"port"`
	Host     string `json:"host,omitempty"`
	HostPort int    `json:"hostPort,omitempty"`
	Off      bool   `json:"off,omitempty"`

	// Extra keeps members written by a newer YACM (see internal/jsonx).
	Extra jsonx.Unknown `json:"-"`
}

// Proxy is an outbound proxy for the first hop of an SSH or telnet session
// (the device or its first SSH jump host). Type "none" turns off
// a proxy the group sets. The login comes from a credential profile.
type Proxy struct {
	Type         string `json:"type"` // socks5, http, none
	Host         string `json:"host,omitempty"`
	Port         int    `json:"port,omitempty"`
	CredentialID string `json:"credentialId,omitempty"`

	// Extra keeps members written by a newer YACM (see internal/jsonx).
	Extra jsonx.Unknown `json:"-"`
}

// Serial holds serial-line parameters.
type Serial struct {
	Device   string `json:"device"` // COM3, /dev/ttyUSB0, /dev/cu.usbserial-...
	Baud     int    `json:"baud"`
	DataBits int    `json:"dataBits"`
	Parity   string `json:"parity"`   // none, even, odd, mark, space
	StopBits string `json:"stopBits"` // 1, 1.5, 2

	// Extra keeps members written by a newer YACM (see internal/jsonx).
	Extra jsonx.Unknown `json:"-"`
}

// LocalOptions are the settings of a local session (Protocol "local").
type LocalOptions struct {
	// Kind: "shell" (a shell on this computer), "docker" or "kubectl".
	Kind string `json:"kind"`
	// Shell: "" (the system's own), a name (powershell, pwsh, cmd, wsl,
	// bash, zsh, fish, sh) or the full path to a program.
	Shell string `json:"shell,omitempty"`
	Dir   string `json:"dir,omitempty"` // starting folder of a shell; "" = home
	// Target is the container (docker) or the pod (kubectl).
	Target    string `json:"target,omitempty"`
	Namespace string `json:"namespace,omitempty"` // kubectl
	Container string `json:"container,omitempty"` // kubectl: container in the pod
	Context   string `json:"context,omitempty"`   // docker or kubectl context
	// Command runs in the container; "" = sh.
	Command string `json:"command,omitempty"`
	// Args follow a program given by its path: only AI agent tabs have
	// them, never stored.
	Args []string `json:"-"`

	// Extra keeps members written by a newer YACM (see internal/jsonx).
	Extra jsonx.Unknown `json:"-"`
}

// OnwardOptions say how sessions go on from an SSH session that is their
// jump host. Mode "" forwards a TCP channel (like ssh -J). Mode "command"
// is for jump hosts that cannot forward (a router, AllowTcpForwarding no):
// YACM logs in to the jump host and types the command (ssh or telnet to
// the device), then answers the device's password prompt.
type OnwardOptions struct {
	Mode   string `json:"mode"`
	SSH    string `json:"ssh,omitempty"`    // command for SSH sessions; "" = DefaultOnwardSSH
	Telnet string `json:"telnet,omitempty"` // command for telnet sessions; "" = DefaultOnwardTelnet

	// Extra keeps members written by a newer YACM (see internal/jsonx).
	Extra jsonx.Unknown `json:"-"`
}

// Commands typed on a jump host by default: they work on Linux, macOS and
// Cisco IOS, IOS XE and NX-OS.
const (
	DefaultOnwardSSH    = "ssh -l <USER> -p <PORT> <HOST>"
	DefaultOnwardTelnet = "telnet <HOST> <PORT>"
)

// IPMIOptions are the settings of an IPMI Serial-over-LAN session.
type IPMIOptions struct {
	// CipherSuite: the RMCP+ cipher suite (3, 17…); 0 = try the usual ones.
	CipherSuite int `json:"cipherSuite,omitempty"`

	// Extra keeps members written by a newer YACM (see internal/jsonx).
	Extra jsonx.Unknown `json:"-"`
}

// VNCOptions are the settings of a VNC session.
type VNCOptions struct {
	// ViewOnly sends no keys and no pointer.
	ViewOnly bool `json:"viewOnly,omitempty"`
	// Exclusive asks the server to disconnect other viewers.
	Exclusive bool `json:"exclusive,omitempty"`
	// Scale: "fit" (the default) shrinks the screen to the tab, "none"
	// shows it at its own size with scroll bars.
	Scale string `json:"scale,omitempty"`

	// Extra keeps members written by a newer YACM (see internal/jsonx).
	Extra jsonx.Unknown `json:"-"`
}

// WebOptions are the settings of a web session.
type WebOptions struct {
	// Scheme: "https" (the default) or "http".
	Scheme string `json:"scheme,omitempty"`
	// Path after the host: "/login", say.
	Path string `json:"path,omitempty"`

	// Extra keeps members written by a newer YACM (see internal/jsonx).
	Extra jsonx.Unknown `json:"-"`
}

// RDPOptions are the settings of an RDP session.
type RDPOptions struct {
	// Scale: "fit" (the default) shrinks the desktop to the tab, "none"
	// shows it at its own size with scroll bars.
	Scale string `json:"scale,omitempty"`
	// Size of the remote desktop, "1920x1080"; empty: the tab's size when
	// connecting.
	Size string `json:"size,omitempty"`
	// KeyboardLayout is the Windows keyboard layout of the session
	// (0x409 US, 0x41a Croatian…); 0: US.
	KeyboardLayout int `json:"keyboardLayout,omitempty"`
	// NoClipboard leaves the clipboard out.
	NoClipboard bool `json:"noClipboard,omitempty"`
	// SignIn: "" logs in as the server asks (NLA, or TLS with the saved
	// password), "logon" sends no password and shows the Windows login
	// screen (TLS without NLA), for Microsoft Entra ID accounts.
	SignIn string `json:"signIn,omitempty"`

	// Extra keeps members written by a newer YACM (see internal/jsonx).
	Extra jsonx.Unknown `json:"-"`
}

// Session is the connection definition of a non-group node.
type Session struct {
	Protocol Protocol `json:"protocol"`
	Host     string   `json:"host,omitempty"`
	Port     int      `json:"port,omitempty"`
	User     string   `json:"user,omitempty"`

	// CredentialID uses a credential profile instead of User/Auth/KeyPath
	// and the session's own secrets. "inherit" takes it from the group.
	CredentialID string `json:"credentialId,omitempty"`

	// SSH
	Auth         AuthMethod  `json:"auth,omitempty"`
	KeyPath      string      `json:"keyPath,omitempty"`
	CertPath     string      `json:"certPath,omitempty"` // empty = auto (<key>-cert.pub)
	Jump         []JumpHost  `json:"jump,omitempty"`
	JumpVia      string      `json:"jumpVia,omitempty"`    // saved SSH session used as jump host (replaces Jump); "inherit"
	Algorithms   AlgoProfile `json:"algorithms,omitempty"` // or "inherit"
	KeepAlive    int         `json:"keepAlive,omitempty"`  // seconds, 0 = off
	AgentForward bool        `json:"agentForward,omitempty"`
	// X11Forward shows graphical programs started on the server on the X
	// server of this computer; X11Display is that X server ("" = $DISPLAY,
	// on Windows localhost:0).
	X11Forward     bool   `json:"x11Forward,omitempty"`
	X11Display     string `json:"x11Display,omitempty"`
	ConnectTimeout int    `json:"connectTimeout,omitempty"` // seconds

	// Anti-idle types AntiIdleText after AntiIdle seconds without typing, only
	// at a CLI prompt; no Enter unless the text contains {enter}.
	// 0 = from the group, -1 = off.
	AntiIdle     int    `json:"antiIdle,omitempty"`
	AntiIdleText string `json:"antiIdleText,omitempty"` // empty = from the group, else "!"
	// KeepName: never offer to rename the session after the device hostname.
	KeepName bool `json:"keepName,omitempty"`

	Serial *Serial `json:"serial,omitempty"`
	// Local: what a local session runs (Protocol "local").
	Local *LocalOptions `json:"local,omitempty"`
	// IPMI: settings of an IPMI Serial-over-LAN session.
	IPMI *IPMIOptions `json:"ipmi,omitempty"`
	// VNC: settings of a VNC session.
	VNC *VNCOptions `json:"vnc,omitempty"`
	// RDP: settings of an RDP session.
	RDP *RDPOptions `json:"rdp,omitempty"`
	// Web: settings of a web session.
	Web *WebOptions `json:"web,omitempty"`
	// Onward: when this SSH session is a jump host, how sessions go on
	// from it (nil = TCP forwarding).
	Onward *OnwardOptions `json:"onward,omitempty"`

	Expect        []ExpectRule   `json:"expect,omitempty"`
	ExpectTimeout int            `json:"expectTimeout,omitempty"` // default per rule, seconds
	InitialReturn bool           `json:"initialReturn,omitempty"` // press Enter once right after connecting
	Before        []LocalCommand `json:"before,omitempty"`
	After         []LocalCommand `json:"after,omitempty"`
	Clusters      []string       `json:"clusters,omitempty"`
	Macros        []Macro        `json:"macros,omitempty"`
	// NetBoxID is the NetBox object the session comes from ("device/12",
	// "vm/7"), for synchronisation; copies do not keep it.
	NetBoxID string `json:"netboxId,omitempty"`
	// SSH port forwards and the outbound proxy (nil: the group's).
	Tunnels []Tunnel `json:"tunnels,omitempty"`
	Proxy   *Proxy   `json:"proxy,omitempty"`

	LogToFile     bool   `json:"logToFile,omitempty"`
	LogDir        string `json:"logDir,omitempty"`
	LogTimestamps bool   `json:"logTimestamps,omitempty"` // date and time at the start of every log line
	LogName       string `json:"logName,omitempty"`       // own log file name template (see Settings.LogNameOwn)

	FontSize    int  `json:"fontSize,omitempty"`
	Scrollback  int  `json:"scrollback,omitempty"`
	PasteDelay  int  `json:"pasteDelay,omitempty"` // ms between pasted lines; 0 = app default, -1 = none
	NoHighlight bool `json:"noHighlight,omitempty"`
	NoAlerts    bool `json:"noAlerts,omitempty"` // no output alerts from this session
	// TermText and TermBackground are the terminal's base text and
	// background colours: "#rrggbb", "theme" for the colours of the theme,
	// or empty to take them from the group or Settings. Colours the device
	// sends and keyword highlighting are not changed.
	TermText       string `json:"termText,omitempty"`
	TermBackground string `json:"termBackground,omitempty"`

	// Extra keeps members written by a newer YACM (see internal/jsonx).
	Extra jsonx.Unknown `json:"-"`
}

// TermColorTheme is the terminal colour value that means "the theme's own".
const TermColorTheme = "theme"

// ValidTermColor reports whether c is a terminal colour value: empty,
// "theme" or "#rrggbb".
func ValidTermColor(c string) bool {
	if c == "" || c == TermColorTheme {
		return true
	}
	if len(c) != 7 || c[0] != '#' {
		return false
	}
	for _, r := range c[1:] {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f' || r >= 'A' && r <= 'F') {
			return false
		}
	}
	return true
}

// Settings are application-wide preferences.
// AIProvider is an AI service the chat can use, with the models offered in
// the chat. Its API key is in the vault under "aichat-key:" + ID.
type AIProvider struct {
	ID   string `json:"id"`
	Kind string `json:"kind"` // anthropic, openai or compatible
	Name string `json:"name,omitempty"`
	// URL of the API: needed for compatible, replaces the provider's own
	// for the others.
	URL    string   `json:"url,omitempty"`
	Models []string `json:"models,omitempty"`
	// Extra keeps members written by a newer YACM (see internal/jsonx).
	Extra jsonx.Unknown `json:"-"`
}

type Settings struct {
	FontFamily string `json:"fontFamily"`
	FontSize   int    `json:"fontSize"`
	// FontWeight of the terminal: "" (regular), "light" or "medium"; bold
	// text from the device is three steps heavier.
	FontWeight string `json:"fontWeight,omitempty"`
	// Default terminal colours for sessions and groups that set none
	// ("" or "theme" = the theme's colours, else "#rrggbb").
	TermText       string `json:"termText,omitempty"`
	TermBackground string `json:"termBackground,omitempty"`
	Scrollback     int    `json:"scrollback"`
	Theme          string `json:"theme"` // dark, light
	CopyOnSelect   bool   `json:"copyOnSelect"`
	RightClick     string `json:"rightClick,omitempty"` // "" or "menu": context menu; "paste": paste at once (PuTTY)
	// PageKeys: "" or "scroll": Page Up/Down scroll the terminal unless a
	// full-screen program (less, vi, top) runs; "device": always sent to it.
	PageKeys string `json:"pageKeys,omitempty"`
	// TabActivity colours the name of a tab that is not on screen when new
	// output arrives in it: "" (red), "orange", "blue", or "off".
	TabActivity string `json:"tabActivity,omitempty"`
	// TreeSize is the size of the session list in percent (0 = 100).
	TreeSize int `json:"treeSize,omitempty"`
	// MiddleClick in the terminal: "" (nothing), "selection" (pastes what
	// was last selected in a YACM terminal), "clipboard", or "both" (the
	// selection; with Shift, or before anything was selected, the
	// clipboard).
	MiddleClick string `json:"middleClick,omitempty"`
	// AIConnector lets AI assistants connect through "yacm mcp" (the MCP
	// connector). Off by default.
	AIConnector bool `json:"aiConnector,omitempty"`
	// The AI chat beside a tab: the providers set up, and the provider
	// (its ID) and model a new chat starts with. API keys are in the vault.
	AIProviders    []AIProvider `json:"aiProviders,omitempty"`
	AIChatProvider string       `json:"aiChatProvider,omitempty"`
	AIChatModel    string       `json:"aiChatModel,omitempty"`
	// AIAgentPaths are where AI agent programs are, by agent ("claude",
	// "codex" …), when YACM does not find them by itself.
	AIAgentPaths map[string]string `json:"aiAgentPaths,omitempty"`
	// AIAgentModels is the model each agent last started with ("" or
	// missing: the agent's own default).
	AIAgentModels map[string]string `json:"aiAgentModels,omitempty"`
	// AIAcknowledged are the AI services (chat provider IDs, "agent:claude"
	// …) the user was told about, before their first use, that session
	// output goes to them.
	AIAcknowledged []string `json:"aiAcknowledged,omitempty"`
	// HostnameRename: when the device prompt shows a hostname different
	// from the session name: "ask" (default), "always" rename, or "off".
	HostnameRename string `json:"hostnameRename,omitempty"`
	// LastSeenVersion is the YACM version whose "What's new" was shown.
	LastSeenVersion string `json:"lastSeenVersion,omitempty"`
	// UpdateCheck: "" not asked yet, "daily" ask GitHub once a day whether
	// a newer YACM is out, "off" never.
	UpdateCheck string `json:"updateCheck,omitempty"`
	// ReopenSessions opens the sessions that were open when YACM closed.
	ReopenSessions     bool   `json:"reopenSessions,omitempty"`
	UseSystemKnownHost bool   `json:"useSystemKnownHosts"` // also trust ~/.ssh/known_hosts
	DefaultLogDir      string `json:"defaultLogDir"`
	// Log file names: a template instead of <name>_<date-time>.log, own
	// templates for groups and sessions, and a change/ticket number asked
	// for when connecting: "" = never, "all" = every session with logging,
	// "groups" = sessions in groups that turn it on.
	// After a reload/reboot command drops the session, wait for the device
	// and reconnect (on unless NoReloadReconnect); stop after
	// ReloadWaitMinutes (0 = 30).
	NoReloadReconnect bool `json:"noReloadReconnect,omitempty"`
	// Output alerts (Alert on highlight rules): on unless NoAlerts;
	// AlertSound plays a short sound. AlertRulesAdded records that the
	// standard alert rules were added to an older rule list once;
	// LinkAlertQuiet that the former link-down alert rule (al-link) was
	// turned into a plain colour rule once.
	NoAlerts          bool   `json:"noAlerts,omitempty"`
	AlertSound        bool   `json:"alertSound,omitempty"`
	AlertRulesAdded   bool   `json:"alertRulesAdded,omitempty"`
	LinkAlertQuiet    bool   `json:"linkAlertQuiet,omitempty"`
	ReloadWaitMinutes int    `json:"reloadWaitMinutes,omitempty"`
	LogNameTemplateOn bool   `json:"logNameTemplateOn,omitempty"`
	LogNameTemplate   string `json:"logNameTemplate,omitempty"`
	LogNameOwn        bool   `json:"logNameOwn,omitempty"`
	AskTicket         string `json:"askTicket,omitempty"`
	// LogNewOff: new and imported sessions do not get "log to file" (by
	// default they do).
	LogNewOff bool `json:"logNewOff,omitempty"`
	// LogSecretsInClear turns off hiding passwords and keys in session logs.
	LogSecretsInClear bool `json:"logSecretsInClear,omitempty"`
	AutoLockMinutes   int  `json:"autoLockMinutes"`
	// LockSessions: what the locked vault means for open sessions. "" (they
	// stay usable: Continue without passwords), "require" (the master
	// password is needed to go on while a session is open), "close" (going on
	// without it closes the open sessions).
	LockSessions string `json:"lockSessions,omitempty"`

	SidebarWidth   int             `json:"sidebarWidth,omitempty"`
	AIChatWidth    int             `json:"aiChatWidth,omitempty"`   // the AI chat beside the tabs
	SidebarHidden  bool            `json:"sidebarHidden,omitempty"` // session list folded away (the Sessions icon)
	PasteDelay     int             `json:"pasteDelay"`              // ms between lines of a multi-line paste
	Highlight      bool            `json:"highlight"`
	HighlightRules []HighlightRule `json:"highlightRules"`
	Snippets       []Snippet       `json:"snippets"`
	NetBoxURL      string          `json:"netboxUrl,omitempty"`
	// Password managers for credential profiles: the KeePass database and
	// its key file, and the Bitwarden program (bw; "" = on the PATH).
	KeePassFile      string           `json:"keepassFile,omitempty"`
	KeePassKeyFile   string           `json:"keepassKeyFile,omitempty"`
	BitwardenProgram string           `json:"bitwardenProgram,omitempty"`
	TeamLibraries    []TeamLibraryRef `json:"teamLibraries,omitempty"`

	// Extra keeps members written by a newer YACM (see internal/jsonx).
	Extra jsonx.Unknown `json:"-"`
}

// TeamLibraryRef is a team library this user follows (Settings > Team
// libraries).
type TeamLibraryRef struct {
	ID     string            `json:"id"`
	Path   string            `json:"path"`
	Logins map[string]string `json:"logins,omitempty"` // library login ID -> your credential profile ID
	// Source is your group the library is published from while you edit
	// it; Revision is the library revision that copy started from.
	Source   string `json:"source,omitempty"`
	Revision int    `json:"revision,omitempty"`

	// Extra keeps members written by a newer YACM (see internal/jsonx).
	Extra jsonx.Unknown `json:"-"`
}

// DefaultSettings returns sane defaults.
func DefaultSettings() Settings {
	return Settings{
		FontFamily:         "Cascadia Mono, JetBrains Mono, Consolas, Menlo, monospace",
		FontSize:           14,
		Scrollback:         10000,
		Theme:              "dark",
		CopyOnSelect:       true,
		RightClick:         "menu",
		HostnameRename:     "ask",
		UseSystemKnownHost: true,
		AutoLockMinutes:    15, // secure default (0.9.0); existing settings keep theirs
		Highlight:          true,
		HighlightRules:     DefaultHighlightRules(),
		AlertRulesAdded:    true,
		LinkAlertQuiet:     true,
		Snippets:           DefaultSnippets(),
	}
}

// DefaultHighlightRules are the keyword colours a new installation starts with.
func DefaultHighlightRules() []HighlightRule {
	r := func(id, pat, color string, bold, bg, ic bool) HighlightRule {
		return HighlightRule{ID: id, Enabled: true, Pattern: pat, Color: color, Bold: bold, Background: bg, IgnoreCase: ic}
	}
	return append(DefaultAlertRules(), []HighlightRule{
		r("hl-bad", `\b(?:down|err-disabled|errdisable|failed|failure|error|errors|denied|invalid|unreachable|timed? ?out|critical|blocking|notconnect|disabled)\b`, "red", true, false, true),
		r("hl-good", `\b(?:up|connected|established|full|forwarding|active|ok|success(?:ful)?)\b`, "green", false, false, true),
		r("hl-syslog", `%[A-Z0-9_]+-[0-7]-[A-Z0-9_]+`, "yellow", true, false, false),
		r("hl-ipv4", `\b(?:25[0-5]|2[0-4]\d|1?\d?\d)(?:\.(?:25[0-5]|2[0-4]\d|1?\d?\d)){3}(?:/\d{1,2})?\b`, "cyan", false, false, false),
		r("hl-mac", `\b(?:[0-9a-f]{4}\.[0-9a-f]{4}\.[0-9a-f]{4}|(?:[0-9a-f]{2}[:-]){5}[0-9a-f]{2})\b`, "magenta", false, false, true),
		r("hl-intf", `\b(?:(?:Gi|Te|Tw|Fa|Fo|Hu|Twe|Fi|Eth?|Po|Vl|Lo|Tu|Se|Mg)[a-zA-Z-]*\d+(?:/\d+)*(?:\.\d+)?|(?:ge|xe|et|ae)-\d+(?:/\d+)*(?:\.\d+)?)\b`, "blue", false, false, false),
	}...)
}

// DefaultAlertRules are syslog messages worth an alert from a session in the
// background: neighbours going down, err-disabled ports, reloads and duplex
// mismatches. They come first, so their colour wins. Links going down are
// left out: a reload of one device takes down links in every session to its
// neighbours, and the alerts would pile up (hl-bad still colours them).
func DefaultAlertRules() []HighlightRule {
	a := func(id, pat string) HighlightRule {
		return HighlightRule{ID: id, Enabled: true, Pattern: pat, Color: "bright-red", Bold: true, Alert: true}
	}
	return []HighlightRule{
		a("al-neighbor", `%(?:BGP-5-ADJCHANGE:.*\bDown\b|OSPF(?:V3)?-5-ADJCHG:.*\bto DOWN\b|DUAL-5-NBRCHANGE:.*\bis down\b|CLNS-5-ADJCHANGE:.*\bDown\b|BFD-6-BFD_SESS_DESTROYED)|RPD_BGP_NEIGHBOR_STATE_CHANGED:.*\bIdle\b`),
		a("al-errdisable", `%PM-\d-ERR_DISABLE:|%ETHPORT-\d-IF_DOWN_ERROR_DISABLED|err-disabled state`),
		a("al-reload", `%SYS-5-RELOAD|%CDP-4-DUPLEX_MISMATCH|%SYS-2-MALLOCFAIL|%PLATFORM-\d-ELEMENT_CRITICAL`),
	}
}

// oldLinkAlert is the link-down alert rule installations before 0.9.0-rc.2
// started with; quietLinkAlert takes its Alert off once.
const oldLinkAlertID, oldLinkAlertPattern = "al-link", `%(?:LINK|LINEPROTO)-\d-UPDOWN:.*changed state to down|SNMP_TRAP_LINK_DOWN`

// quietLinkAlert keeps the old link-down rule as a colour rule without an
// alert, unless the user changed its pattern.
func quietLinkAlert(rules []HighlightRule) []HighlightRule {
	for i := range rules {
		if rules[i].ID == oldLinkAlertID && rules[i].Pattern == oldLinkAlertPattern {
			rules[i].Alert = false
		}
	}
	return rules
}

// DefaultSnippets seed the command library with a few examples.
func DefaultSnippets() []Snippet {
	return []Snippet{
		{ID: "sn-int-brief", Name: "Interfaces, brief", Folder: "Cisco IOS", Text: "show ip interface brief", Return: true},
		{ID: "sn-int", Name: "One interface", Folder: "Cisco IOS", Text: "show interfaces {interface}", Return: true},
		{ID: "sn-run-int", Name: "Interface configuration", Folder: "Cisco IOS", Text: "show running-config interface {interface}", Return: true},
		{ID: "sn-log", Name: "Search the log", Folder: "Cisco IOS", Text: "show logging | include {text}", Return: true},
		{ID: "sn-bgp", Name: "BGP neighbours", Folder: "Cisco IOS", Text: "show ip bgp summary", Return: true},
	}
}

// Secret keys used in the vault.
func SecretPassword(nodeID string) string   { return "node/" + nodeID + "/password" }
func SecretPassphrase(nodeID string) string { return "node/" + nodeID + "/passphrase" }
func SecretJumpPassword(nodeID string, hop int) string {
	return "node/" + nodeID + "/jump/" + itoa(hop) + "/password"
}
func SecretExpect(nodeID, ruleID string) string {
	return "node/" + nodeID + "/expect/" + ruleID
}

// Vault keys of a credential profile.
func SecretCredPassword(credID string) string   { return "cred/" + credID + "/password" }
func SecretCredPassphrase(credID string) string { return "cred/" + credID + "/passphrase" }
func SecretCredPrefix(credID string) string     { return "cred/" + credID + "/" }

// Colors are the colour names a node can carry.
var Colors = []string{"red", "orange", "yellow", "green", "teal", "blue", "purple", "gray"}

// ValidColor reports whether c is empty, "none" or a known colour.
func ValidColor(c string) bool {
	if c == "" || c == "none" {
		return true
	}
	for _, k := range Colors {
		if c == k {
			return true
		}
	}
	return false
}

// SecretPrefix is the prefix of every secret belonging to a node.
func SecretPrefix(nodeID string) string { return "node/" + nodeID + "/" }

func itoa(i int) string { return strconv.Itoa(i) }

// ViaTCP says whether sessions of the type can go through SSH jump hosts
// and the outbound proxy (they are a TCP connection to the device).
func (p Protocol) ViaTCP() bool {
	switch p {
	case ProtoSSH, ProtoTelnet, ProtoVNC, ProtoRDP, ProtoWeb:
		return true
	}
	return false
}

// DefaultPort returns the conventional port for a protocol.
func DefaultPort(p Protocol) int {
	switch p {
	case ProtoSSH:
		return 22
	case ProtoTelnet:
		return 23
	case ProtoIPMI:
		return 623
	case ProtoVNC:
		return 5900
	case ProtoRDP:
		return 3389
	case ProtoWeb:
		return 443
	}
	return 0
}

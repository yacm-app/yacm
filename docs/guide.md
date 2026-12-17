# YACM user guide

The complete reference: everything YACM does, where to find it and how it
behaves. The [README](../README.md) has the overview; importing and the file
formats are in [import-export.md](import-export.md), security in
[security-compliance.md](security-compliance.md).

- [Getting started](#getting-started)
- [Sessions, groups and finding them](#sessions-groups-and-finding-them)
- [Logins](#logins)
- [Connections: SSH, telnet, serial, IPMI, RDP, VNC, web, local, jump hosts](#connections-ssh-telnet-serial-ipmi-rdp-vnc-web-local-jump-hosts)
- [Files and file servers](#files-and-file-servers)
- [Tunnels and proxies](#tunnels-and-proxies)
- [Working in the terminal](#working-in-the-terminal)
- [Session logs](#session-logs)
- [Team libraries](#team-libraries)
- [Your data](#your-data)
- [Security model](#security-model)
- [Trying it without hardware](#trying-it-without-hardware)
- [Shortcuts](#shortcuts)
- [Not supported](#not-supported)

## Getting started

On the first start YACM asks for a **master password** (at least 12
characters). It encrypts every password and passphrase you save; it is never
stored, and without it the saved passwords cannot be recovered. *Set up
later* starts without a vault; YACM then asks for passwords when connecting.

On Windows and macOS the vault can also open with **Windows Hello** or
**Touch ID** (Settings > Security > *Unlock the vault with Windows Hello*).
Windows (encrypted for your user with DPAPI) or the Mac's keychain keeps the
vault key on this computer, and Hello or Touch ID confirms each unlock. YACM
asks by itself at start and when you click the lock to unlock; after you
lock it, or after the auto-lock, it asks only when you click *Unlock with
Windows Hello*. The master
password keeps working. After a new master password, Hello or Touch ID needs
the new password once on each computer. If YACM closed while it waited for
Hello or Touch ID, the next start does not ask by itself: type the master
password, or click *Unlock with Windows Hello*.

The welcome screen offers three ways in:

- **Import your sessions** from SecureCRT, Xshell, MobaXterm, mRemoteNG,
  Royal TS, PuTTY, Ásbrú, `~/.ssh/config`, a CSV or Excel list or NetBox
  ([details](import-export.md)). Configurations in their default locations
  are found automatically.
- **Add your team's library**, if a colleague has published one (see
  [Team libraries](#team-libraries)).
- **Try the demo device**, a separate download from the release page (see
  [Trying it without hardware](#trying-it-without-hardware)). When the demo
  is unpacked next to YACM, one click imports its sessions.

The bar on the left edge has the tools: Sessions (click again to fold the
list away for a wider terminal), Saved commands, Credential profiles and
File servers and tunnels; Settings and the vault padlock are at its bottom.
Hovering shows each label.

## Sessions, groups and finding them

- **Session tree**: groups, drag and drop, duplicate, an icon per connection
  type, and colours (red for production, green for the lab) shown on the tab,
  the terminal edge and in the tree. Ctrl/Shift+click selects several sessions
  to connect, edit, export or delete together.
- **Sorted folders**: right click a folder (or the empty space below the
  tree, for the top level) > *Sort by*: name (r2 before r10), address
  (10.0.0.9 before 10.0.0.10), connection type, opened last, or the
  subfolders with the most sessions first. The folder stays sorted: new and
  renamed sessions take their place. *Also its subfolders* sorts the
  subfolders the same way unless they have a sort of their own. Dragging
  sessions into a different order asks to turn the sorting off, and the
  order on screen becomes yours. Team library folders and the top level keep
  their sorting on this computer only; a team library never carries it.
- **Group defaults**: a group gives its sessions a credential profile, a jump
  host, an SSH algorithm profile, a colour and terminal colours. Sessions set
  to *From group* use them, also in subgroups, so moving a site behind a new
  bastion is one change.
- **Edit many sessions at once**: select them (or right click a group >
  *Edit all sessions in it*) and the usual session editor opens for all of
  them. What you change is set in each session; everything you leave alone
  stays as it is in each. Name, address and description stay each session's
  own. Settings that differ show the first session's value, and the top of
  each section names them. Lists (automation rules, saved commands, tunnels,
  tags, local commands) are added to each session's list, replace it, or
  remove the matching entries, as you choose. A dot marks the sections you
  changed, and a summary asks before anything is saved. SSH and telnet
  sessions can switch type together (serial consoles stay); going to SSH can
  remove the rules that typed the telnet login.
- **One field to find and connect** (above the tree): typing part of a name,
  address, group or tag filters the tree. Enter connects to the session whose
  name or address is exactly what you typed (or the only match), opens a quick
  connect for an address nothing saved has (`admin@10.0.0.1:2222`,
  `telnet://10.1.1.1`, `serial://COM3?baud=9600`), or with several matches
  moves the choice into the tree. A line under the field says which it will
  be. A quick SSH connect uses the *Compatible* algorithm profile (post-quantum
  key exchange first, SHA-1 key exchange and `ssh-rsa` only if the device
  offers nothing better), so older gear connects without a saved session.
- **Go to session** (Ctrl+Shift+O, ⌘O on a Mac) ranks matches among
  thousands of sessions and lists the ones you opened last; Shift+Enter opens
  one next to the current tab.
- **Tags** are labels across folders (CORE in every site); clicking a tag
  opens all its sessions at once.
- **Favourites** (right click > *Add to favourites*) show at the top of the
  tree and first in Go to session, per computer. *Copy address* copies
  `user@host` of one or several sessions for a ticket or a chat.
- **Session name from the hostname**: after login YACM reads the hostname in
  the prompt (`core-sw1#`) and offers to rename a session that was created by
  IP address. It can also rename automatically or never (Settings > General,
  or *Keep this name* per session).

## Logins

- **Credential profiles**: one login (user name plus password, key file or
  agent) shared by many sessions. When your directory password changes,
  change it once in the profile and every session follows. Profiles also fill
  `<USER>` and `<PASS>` in telnet and serial automation.
- **Passwords from KeePass or Bitwarden**: a credential profile can take
  its password from a KeePass database (`.kdbx`, with a key file if it has
  one) or from Bitwarden (through its `bw` command line program, signed in
  once with `bw login`) instead of the YACM vault: *Password kept in* >
  *KeePass* or *Bitwarden*, with the entry (KeePass: `Group/Title`, a title or
  its UUID; Bitwarden: the item's name or ID) and *Check*, which also puts the
  entry's user name in the profile. The database is
  chosen in Settings > Integrations. YACM only reads it, asks for its master
  password when a session first needs it, and locks it with the vault; the
  password is read each time it is needed, so a change in KeePass or
  Bitwarden counts at once.
- **The vault** keeps every password, passphrase and token encrypted (see
  [Security model](#security-model)). It locks after 15 idle minutes by
  default (Settings > Security) and when YACM closes; the padlock on the left
  edge shows its state. Showing a stored password asks for the master
  password again. The lock screen covers the open sessions and takes no
  keys for them; *While YACM is locked, open sessions* sets what happens
  next: they stay usable (*Continue without passwords*, the default), they
  need the master password, or going on without it closes them. Sessions
  stay connected while YACM is locked.
- **Login automation**: ordered wait-for/send rules with regular
  expressions, per-rule timeouts, *stop* or *skip* on timeout, hidden values
  kept in the vault, and the tokens `<USER> <PASS> <HOST> <PORT> <NAME>`. A
  rule with nothing to wait for sends at once, and "Press Enter once right
  after connecting" wakes up consoles and terminal servers. A one-click
  "Cisco enable login" preset is included.
- **Local commands** before connecting and after disconnecting (optionally
  confirmed), with `YACM_HOST`, `YACM_PORT`, `YACM_USER` and `YACM_NAME` set.

## Connections: SSH, telnet, serial, IPMI, RDP, VNC, web, local, jump hosts

- **SSH** uses an embedded client (`golang.org/x/crypto/ssh`), so it behaves
  the same on every operating system:
  - three **algorithm profiles**: *Secure* (default; post-quantum
    `mlkem768x25519-sha256`, curve25519, AES-GCM, ChaCha20), *Compatible*
    (adds SHA-1 key exchange and `ssh-rsa` for IOS 15-era gear) and *Legacy*
    (adds CBC, 3DES and group1, and accepts RSA keys shorter than 1024
    bits, such as the 768-bit host keys of very old devices; the host key
    question shows the key's size). A failed negotiation says which profile
    to try;
  - password, keyboard-interactive (including two-factor prompts), private
    keys in OpenSSH/PEM format or **PuTTY `.ppk`** (versions 2 and 3, no
    conversion), **OpenSSH user certificates** (`<key>-cert.pub` is picked up
    automatically) and the SSH agent (Windows OpenSSH Authentication Agent or
    `SSH_AUTH_SOCK`);
  - **known_hosts** in OpenSSH format with `@cert-authority` (host
    certificates), `@revoked` and hashed entries; unknown and changed keys are
    shown with their SHA256 fingerprints before anything is sent;
  - keepalives, agent forwarding (off unless enabled per session) and RFC 4335
    break;
  - **X11 forwarding** (off unless enabled per session, *Edit > Authentication*),
    as `ssh -X`: graphical programs started on the server open their windows
    on this computer. It needs an X server here (the Linux desktop, XQuartz on
    macOS, VcXsrv or Xming on Windows) and `X11Forwarding yes` on the server.
    The display comes from `DISPLAY` (Windows: `localhost:0`) or the session.
    Like OpenSSH, the server only gets a made-up cookie; the real one of the
    local X server never leaves this computer. The server can see and type
    into the windows it opens, so use it only with servers you trust.
- **Jump hosts**: pick a saved SSH session as the jump host by searching
  (favourites and sessions already used as jump hosts come first); its
  address, login and its own jump host are used, so chains work and a bastion
  is changed in one place. Hops can also be entered by hand. Each hop checks
  its own host key and negotiates its own algorithm profile. Telnet sessions
  can go through SSH jump hosts too (encrypted up to the jump host).
- **Jump hosts that do not forward** (a router, or a server with
  `AllowTcpForwarding no`): in the jump host's own session, *Jump hosts* >
  *When other sessions use this one as their jump host* > *Type a command*.
  Sessions that go through it then log in to the jump host, type
  `ssh -l <USER> -p <PORT> <HOST>` or `telnet <HOST> <PORT>` (or your own
  command, such as `telnet <HOST> /vrf MGMT`), answer the device's user name
  and password prompts, and start their automation once the device is
  reached. If the jump host cannot reach the device, or the device closes the
  connection later, the tab disconnects instead of leaving you on the jump
  host in a tab named after the device. The session is still the device: its
  address, tags, logs, Go to session and reload watch work as usual.
- **Telnet** (RFC 854 with ECHO, SGA, TERMINAL-TYPE and NAWS), clearly marked
  as unencrypted.
- **Serial consoles**: COM ports and `/dev/ttyUSB*`, USB adapters listed with
  their product name, any baud rate, parity and stop bits, and *Break* in the
  status bar for ROMMON and password recovery.
- **IPMI Serial-over-LAN**: a session of type *IPMI SOL* opens a server's
  serial console through its BMC (iDRAC, iLO, Supermicro or any IPMI 2.0
  BMC) over UDP 623, without the vendor's web page or Java. The host is the
  BMC's address, the login is the BMC user (it needs IPMI over LAN and
  Serial-over-LAN rights, and can come from a credential profile), and the
  cipher suite is picked automatically (17, then 3) unless you choose one.
  The server's own login follows in the terminal, so automation rules work
  as on a serial console. `~.` at the start of a line ends Serial-over-LAN;
  closing the tab does too. If the BMC reports that another SOL session is
  open, close that one first. SOL goes straight to the BMC: no jump hosts,
  tunnels or proxy.
- **RDP (Windows remote desktops)**: a session of type *RDP* opens a
  Windows server or PC, or a Linux machine with xrdp, in a tab, with YACM's
  own Remote Desktop client (no mstsc or FreeRDP needed, also on macOS and
  Linux). The connection is encrypted with TLS; the first time, YACM shows
  the server's certificate and asks whether to trust it, and asks again if
  it changes (trusted certificates are kept in `known_certificates` in the
  data folder). With Network Level Authentication YACM logs in before the
  desktop shows: the user (`DOMAIN\user`, `user@domain` or a local user)
  and the password come from the session, a credential profile or the
  vault, or YACM asks and asks again if the server refuses them. Servers
  without NLA show the Windows login screen when no password is saved.
  *Sign-in > Windows login screen* (*Edit > Connection*) sends no password
  and always shows that screen (the host needs NLA off). That is the way
  for **Microsoft Entra ID accounts** from a computer outside their
  organization: Windows takes their password with NLA only from computers
  joined to the same tenant. Log in on that screen as
  `AzureAD\user@domain` (it has no clipboard, and `\` and `@` follow the
  session's keyboard layout). The
  desktop is the size of the tab when connecting (or a fixed size, *Edit >
  Connection*); *Reconnect* takes the tab's new size. The keyboard layout
  of the session is set in the session (Windows uses it for the keys you
  press). The clipboard works both ways for text: what you copy here can
  be pasted there and the other way round (turn it off per session).
  Remote Desktop Session Hosts and xrdp get a temporary licence as any
  client without one. *Send* in the status bar has Ctrl+Alt+Del, the
  Windows key and *Type the clipboard*. RDP goes through SSH jump hosts and
  the outbound proxy like VNC. Not there yet: sound, drives and printers,
  smart cards, Remote Desktop Gateway, and the old RDP security without
  TLS (Windows XP and Server 2003).
- **VNC remote desktops**: a session of type *VNC* opens the desktop of a
  server, a jump box or a lab VM in a tab, with YACM's own VNC client (no
  viewer to install). It works with TigerVNC, TightVNC (also through its
  own Tight login), UltraVNC and RealVNC set to a *VNC password*, x11vnc,
  the VNC servers of hypervisors and macOS Screen Sharing (which asks for
  the Mac's user name too). The new password login of TightVNC 4 (SRP-6a),
  UltraVNC's encryption plugin and MS Logon speak only to their own
  viewers: give TightVNC Server a traditional VNC password, turn the
  UltraVNC ones off in its server settings and restart its service; YACM
  says which one the server asks for. The port is 5900 plus the
  display number. The password is kept in the vault or asked for, and asked
  again if the server refuses it. The connection can go through SSH jump
  hosts (encrypted up to the jump host) or the outbound proxy. When the
  server offers VeNCrypt with a certificate (X.509: TigerVNC with
  `-X509Cert`, Proxmox and other hypervisors), YACM uses it: the connection
  is TLS, the certificate is shown once with its fingerprint to accept and
  kept in `known_certificates`, and the login inside it is none, the VNC
  password, or a user name and password. VeNCrypt with anonymous TLS
  (TLSVnc and the like) is not supported; YACM then logs in another way the
  server offers. Otherwise VNC is not encrypted, as the status bar says. The desktop shrinks to fit
  the tab or shows at its own size with scroll bars (*Edit > Connection*, or
  *Own size* / *Fit* in the status bar). Keys and the mouse go to the remote
  desktop, except YACM's own shortcuts; *Send* in the status bar has
  Ctrl+Alt+Del, *Send the clipboard to the remote clipboard* and *Type the
  clipboard*, which types the text key by key for login screens the
  clipboard does not reach. Text copied on the remote desktop lands on this
  computer's clipboard. *View only* sends nothing; *Disconnect other
  viewers* asks the server for the desktop alone. VNC sessions take part in
  tags, Go to session and reopening at start. Servers that offer only
  RealVNC's RA2 or VeNCrypt with anonymous TLS need *VNC password* switched
  on; YACM says which logins the server offered.
- **Web pages**: a session of type *Web page* opens the web page of a device
  (a firewall, iDRAC or iLO, a wireless controller, MikroTik WebFig) in a
  tab, shown by the system's web engine (WebKitGTK on Linux, WebView2 on
  Windows, WebKit on macOS; *Open in browser* opens the page in your
  browser). Each session keeps its own cookies and logins: in `web/` of the
  local data folder on Linux and Windows, in the system's web data on
  macOS 14 and newer (macOS 13 keeps them only while the tab is open). A certificate
  the computer does not trust is shown with its fingerprint, like a host
  key, and kept in `known_certificates` once you accept it. *Fill login*
  types the session's user name and password into the page's login form
  without submitting it; pages that ask with a browser login window get them
  directly. Through SSH jump hosts the page goes through a SOCKS proxy that
  YACM runs on 127.0.0.1 over the last jump host while the tab is open; the
  outbound proxy works too (on a Mac both need macOS 14 or newer). On
  Windows one session's page is open in one tab at a time when it goes
  through a jump host or a proxy. While a dialog or a menu of YACM is open the page
  hides, since nothing can be drawn over it.
- **Local terminals**: a session of type *Local* opens a shell on this
  computer in a tab (PowerShell, PowerShell 7, Command Prompt, WSL or Git
  Bash on Windows; your login shell, bash, zsh or fish on macOS and Linux; or
  any program by its path), or a shell in a container: *Docker container*
  (`docker exec -it`) and *Kubernetes pod* (`kubectl exec -it`, with
  namespace, container and context). They get everything a session has:
  highlighting, logs, saved commands, Type to many and automation. Right
  click the empty space below the tree > *Open a local terminal*, or type
  `local://` in the search field, for one that is not saved. A local session
  from someone else's file (a `.yacm` import or a team library) never runs a
  program by its path; it opens your own shell instead.
- **Reconnect after a reload**: when a session drops after `reload`,
  `reboot`, `request system reboot`, `install … activate` and the like, YACM
  tries the device every few seconds (through its jump host) and reconnects
  once it answers, for up to 30 minutes. Any tab can also *Wait for the device
  and reconnect* from its menu.
- **Anti-idle**: while you are not typing, YACM types `!` on the command line
  every chosen number of seconds, without Enter, so the device does not log
  the session out on exec-timeout. Before your next key the `!` are erased
  again, so your command starts on a clean line. It types only at a prompt
  ending in `>` or `#`, never at `[confirm]` or a password question and never
  while pasting or while automation runs. The text can be changed (`{enter}`
  adds Enter, for systems that count whole lines). Per session or as a group
  default.

## Files and file servers

- **Send file and Get file through jump hosts**: copy files between this
  computer and a device over the session's own SSH connection, through all
  its jump hosts, without staging them on the bastion. SFTP where the device
  has it (Linux, Junos, NX-OS), SCP with `dir` and `show file systems` on
  Cisco IOS and IOS XE. YACM checks the free space first, keeps the device's
  file name for downloads and compares MD5 checksums afterwards
  (`verify /md5`, `show file … md5sum`, `md5sum`, `file checksum md5`,
  `verify /md5 file:` on Arista EOS). Without an MD5 check it makes sure the
  device kept the file under its name and size.
- **Files tab** (right click an SSH session > *Browse files*, or *Files ▾* in
  the status bar): this computer on the left, the device on the right with
  its file systems, drag and drop, delete, rename and new folders (SFTP), and
  a list of transfers with speed and MD5 results. Opened from a terminal tab
  it uses that tab's connection, so there is no second login (MFA).
  - Cisco IOS takes one SSH channel per connection and closes the connection
    after each command; YACM reconnects for every command (over the same
    jump hosts, with the password that worked) and uses a connection of its
    own when the terminal holds the channel. Several transfers start in
    parallel; a device that takes one at a time gets them one after the
    other. A device that offers SFTP but never answers falls back to SCP
    after 5 seconds. Folder listings are read from Cisco IOS, IOS XE, NX-OS
    and Huawei VRP.
  - Network devices end a file name at a space, so YACM offers to send such
    files with underscores (`cbr copy.txt` as `cbr_copy.txt`).
  - Folders are copied with everything in them: from a device in both
    directions over SFTP, and from network devices with SCP (such as
    `flash:/configs` to this computer). Up to 20,000 files and 32 folders
    deep; symbolic links on this computer are not followed.
  - A transfer over SFTP that stops part-way (the connection dropped, or
    *Cancel*) can go on with *Resume*: a download from its `.part` file, an
    upload from what the server already has. If the connection dropped,
    press *Reconnect* first. The `.part` file is removed with *Clear
    finished*, when the tab closes and when YACM closes.
  - When a Linux server refuses a file (no permission to write there, as in
    `/etc`), *Send with sudo…* sends it into a new folder in `/tmp` that
    only your user can open, then shows the command that copies it into
    place (`sudo cp`, so a replaced file keeps its owner and mode) and
    removes the folder. *Type into* types it into the session's terminal
    tab without Enter; sudo asks for your password there.
- **Command output to a file** (*Files ▾ > Save command output to file…*):
  types one command into the open session (SSH, telnet or serial, with the
  rights the session has, enable mode included), answers `--More--` and the
  pagers of other vendors, and saves everything up to the next prompt, for
  example `show tech-support` into `tech-support_<hostname>_<date>.txt`. A
  list of common commands per vendor (Cisco, Arista, Juniper, Huawei, Linux)
  fills it in; the terminal shows one line saying where the output went.
- **File servers** (the server icon on the left edge, or right click a tab
  > File servers…; they open in a tab of their own, so the session stays in
  reach while you build the command): TFTP, HTTP and SCP/SFTP servers on
  this computer for devices that copy by themselves
  (`copy tftp:`, `copy http:`, `copy scp:`, `copy sftp:`; SFTP runs on the
  SCP server, with the same port and login), on one shared folder (by
  default its own, *YACM file servers* in Downloads, never Downloads or the
  home folder itself), with uploads and HTTP folder listing off until you
  switch them on, allowed device addresses, a generated SCP password and
  switching off after 15 minutes without transfers. An **FTP** server is
  there for old devices that know only `copy ftp:` (some switches, UPS
  cards): it has a generated login like SCP, offers passive and active mode
  (active only back to the device's own address), and can keep its data
  connections to a port range for a firewall. FTP is not encrypted, so the
  password and the files cross the network in clear text; it is meant for a
  lab or management network. An upload may be at most
  16 GB and always leaves 1 GB free on the disk; stopping a server also
  disconnects devices that are logged in to it. Devices reach only files in
  the shared folder: a symbolic link in it that leads elsewhere (or any
  absolute link) is refused.
  - The **command helper** writes the copy command for Cisco IOS / IOS XE,
    NX-OS and IOS XR, Arista EOS, Juniper Junos or Linux with the address the
    device reaches, and types it into the session in front (or another
    connected one). *Choose…* picks the file on this computer, or, for copies
    from the device, in a list of the device's file systems.
  - For a device behind a jump host it opens a **reverse tunnel** on the jump
    host, and a server you reach over SSH that cannot connect back to this
    computer (VPN, NAT) copies through a tunnel in that session.
  - TFTP answers from the port it listens on, so stateful filters on the
    device (Arista EOS) and NAT let the replies in. When a device reads the
    start of a file and stops before the real copy (Cisco IOS XE checks the
    image first), that is listed as the device's check, not as an error.
  - A file name with spaces goes into the command with underscores, and the
    servers send the file for it.
  - On Linux, ports below 1024 need administrator rights: for TFTP on port 69
    (or SCP on 22) YACM offers to give itself that right, and only itself
    (`setcap cap_net_bind_service=+ep` on its program; the system asks for the
    password, and again after an update). Versions before 1.1 allowed these
    ports for every program instead; to undo that, delete
    `/etc/sysctl.d/60-yacm-file-servers.conf` and restart the computer.

## Tunnels and proxies

- **Port forwards** per session: local (`-L`), remote (`-R`) and dynamic
  (`-D`, a SOCKS5, SOCKS4a and HTTP proxy), started when the session
  connects, with traffic and errors in *Tunnels* in the status bar, and
  tunnels for one connection only. Local tunnels listen on 127.0.0.1 unless
  you allow other computers. The *File servers* tab (left edge)
  lists the tunnels of all sessions, with Stop and Go to tab.
- **Outbound proxy**: reach the device, or its first SSH jump host, through
  a company SOCKS5 or HTTP proxy, for SSH and telnet sessions, with its login
  from a credential profile, per session or for a whole group.

## Working in the terminal

- **Alerts from background sessions**: neighbours going down, err-disabled
  ports, reloads and duplex mismatches in a session you are not looking at
  mark its tab and show a message with *Show*; on Windows the taskbar button
  flashes. Alerts that arrive while the message is up join it, so a reload
  that takes down neighbours in many sessions shows one message. *Turn off…*
  in the message stops alerts for that tab, for that kind of message or
  altogether. Links going down are coloured but do not alert (a reload would
  raise one in every session to its neighbours); any highlighting rule can be
  made an alert (at most one per rule and session every 30 seconds).
- **Highlighting**: `down`, `err-disabled`, syslog messages
  (`%LINK-3-UPDOWN`), IP and MAC addresses and interface names in colour. The
  rules are regular expressions, editable in Settings with a live preview,
  and can be turned off per session. *Highlight* in the status bar (or select
  text > *Highlight this*) colours up to five words or `/regular
  expressions/` in one session; *Keep as a highlighting rule* makes one
  permanent.
- **Type to many**: a command field sends each command to the open sessions
  you tick (an *All* box ticks them all; a session opened later never joins
  by itself). While the field is empty, Space, Enter and Ctrl+C go to the
  sessions too, so `--More--` pages on. What you type or paste in a terminal
  still goes to that session only.
- **Saved commands** (*Commands…* in the status bar, Ctrl+Shift+Space, or
  right click > *Send saved command*; the *Saved commands* icon edits the
  library): commands with `{placeholders}` asked for before sending, for
  example `show running-config interface {interface}`, sent to the active
  session (also while Type to many is on). A session's own commands come
  first. Select text > *Save as command* keeps it.
- **Split view**: two sessions side by side, stacked, or four in a grid. Drag
  a tab or pane title onto another pane to move or swap sessions, or use the
  tab menu or Ctrl+Shift+Alt+arrow (⌘⌥+arrow on a Mac). Drag the bar between
  panes (or use the arrow keys on it) to give one side more room; a double
  click puts it back in the middle.
- **Terminal colours** per session, per group and as the default, for example
  a dark red background for production. Colours the device sends and
  highlighting stay as they are.
- **Safe pasting**: a confirmation before pasting more than one line, an
  optional pause between pasted lines for slow consoles (globally and per
  session), and a right-click menu with Copy, Paste and *Copy and paste*. Right
  click can also paste at once (Settings > Terminal). A program that takes the
  mouse (`mc`, `htop`) selects text itself; to select for YACM's Copy, hold
  Shift while dragging (Option on a Mac). In an AI agent's terminal the mouse
  selects for YACM as usual (agents need no clicks), and what the agent
  copies by itself goes to the clipboard too.
- **Break**: *Send break* in the tab and terminal menus and Ctrl+Break (⌘. on
  a Mac) send a serial line break, telnet BRK or SSH break request (for
  ROMMON and password recovery, also through console servers).
- **Scrolling**: Page Up and Page Down scroll the terminal, except while a
  full-screen program (`less`, `vi`, `top`) runs on the device; Shift+Page
  Up/Down always scroll. Find in scrollback, copy on select.
- **Font size per tab** with Ctrl+mouse wheel, Ctrl+Shift+Plus/Minus or *Aa*
  in the status bar (which also resets it or keeps it for the session); the
  font weight is in Settings > Appearance. *Clone session* in the tab menu
  opens a second connection to the same device.

## Session logs

- Session logs are text files, optionally with the date and time at the start
  of every line. New and imported sessions log by default (Settings > Session
  logs); a log is never overwritten.
- **File names from a template**: `{group}/{name}_{date}_{time}.log`, with
  `{host}`, `{user}`, `{protocol}`, `{path}` (one folder per group),
  `{stamp}` (date and time without dashes, `20261113-103743`) and `{ticket}`,
  optionally per group or session. Without a template a log is named
  `{name}_{stamp}.log`; the template `{name}_{stamp}.txt` keeps that name with
  a `.txt` ending. Log files end in `.log` or `.txt`; any other ending gets
  `.log` added.
- **Change or ticket numbers**: YACM can ask for a change or ticket number when
  connecting (for every session that logs, or only in groups that ask), so a
  log is easy to find for an audit.
- Passwords, keys and SNMP communities printed by `show running-config` or
  `show configuration` (IOS, NX-OS, ASA, Junos, EOS) are written as `*****`
  in the log; the terminal shows them as they are.

## AI chat

The AI panel beside the terminal has two sides: **Chat** and **Agent**
(below). The chat is like the chat in VS Code: the AI sees what the tab
shows, runs commands in it and explains what it finds. Open the panel with
**Ctrl+Shift+I** (**Cmd+I** on a Mac), the **AI** button on the left, the tab
menu > **Open beside > AI**, or right click a session in the list > **Open
beside > AI** (it connects the session first); select output in the
terminal and right click > **Ask AI about the selection** to ask about that
part.

- **What goes where.** What you ask and what the session shows goes to the
  service you choose. YACM masks the passwords and keys it knows, but
  configurations and output can hold other things your company keeps
  private. Before the first use of each service YACM asks once (**Settings >
  AI > Ask again** asks again); the line under the message field says where
  the chat goes. A server on this computer (Ollama, LM Studio) keeps
  everything here and is not asked about.

- Set it up in **Settings > AI**: add one or more
  providers (**Anthropic**, **OpenAI**, or an **OpenAI-compatible server**
  such as GitHub Models, Azure OpenAI, OpenRouter, Ollama or LM Studio), each
  with its API key and the models you want to choose from (**Load models**
  lists what the key may use; type part of a name). Two accounts of the same
  provider can be added, each with a name. The keys are kept in the vault.
  Use is billed to each provider's API account; Claude Max, Ultra and Team
  plans include monthly API credits once a Claude Console organization is
  linked to the plan.
- The model name under the message field switches between the models of all
  providers: the choice holds for this tab from its next question on (the
  conversation goes on with the new model) and for new chats.
- Each tab has its own conversation; **New chat** starts over. When you ask
  the first question, the chat takes what the tab shows and its recent
  scrollback, and follows the output from then on.
- Commands: the chat runs what **AI assistants may run** allows in the
  session, the same as for agents and the AI connector. With **Nothing** it
  runs nothing: it reads the tab and gives commands in code blocks. With
  **Show commands only** show commands (as for AI assistants below) run at
  once and the AI gives any other command in a code block. With **Show
  commands; other commands after I approve them** every other command
  appears in the chat with **Run** and **Skip** and is sent only when you
  click **Run**. A command that was not run shows why, with a button to the
  setting. Pagers are answered by themselves; a command ends when the prompt
  comes back.
- A code block in an answer has **Copy**, and **Insert** for one command
  (it goes to the prompt; you press Enter) or **Send all** for several lines:
  after you confirm, they go to the device one at a time, each after the
  prompt comes back, with pagers answered (pasted at once, a `--More--`
  would take the first letter of the next line). A question from the device,
  such as copy's `Destination filename`, stops it for you to answer.
- What the session prints goes to the provider you chose, with passwords and
  keys masked as in session logs. Passwords themselves are never sent. Every
  command goes into `mcp-audit.log`, marked `YACM chat`.
- **Questions about YACM.** Ask the chat how to set something up in YACM or
  why YACM does something: it looks it up in this guide, which is built into
  YACM (*Looked in the YACM guide* in the chat).
- **Replies are written by AI** (the model you chose, through your own key)
  and can be wrong. **Report** under a reply (or right click it) tells the
  YACM authors about a harmful or inappropriate one: it opens an email to
  support@yacm.app with the reply and the model, which you can edit before
  you send it (**Copy** if no mail program opens).

## AI agents beside a session

An AI agent that runs in a terminal (Claude Code, Codex, Gemini CLI, GitHub
Copilot CLI or Grok Build) can work beside a session: in the AI panel,
choose **Agent**, pick the agent and, if you like, its model (Claude Code:
opus, sonnet or haiku; the others take the model's name; empty: the
agent's own default), and click **Start**. The agent runs right there in
the panel, beside the session, as the agents in VS Code's side bar do.
These are programs for the command line, not the desktop apps of the same
companies.

- Install the agent yourself and sign in to it with your own account or
  subscription (Claude Pro or Max, ChatGPT, Google, Copilot, SuperGrok); YACM
  never sees that sign-in. **Settings > AI > AI agents** shows
  which agents YACM found and takes the path of one it did not find.
- The agent works on devices only through YACM's AI connector (below), which
  YACM offers to turn on: **current_session** connects it to the session you
  look at, with what its screen shows, and the group's rules, your approval
  of other commands and the audit log apply as for any assistant. When you
  show another session, that one becomes the agent's current session. The
  agent can also look things up in this guide (**yacm_help**, below), so it
  can help with YACM itself.
- One agent runs in the panel at a time. It keeps running when you switch
  to **Chat**, close the panel or open another tab. The bar under it has
  **Stop**, **Restart** (both end its conversation) and **Open as tab**,
  which moves the running agent into a tab of its own beside the session
  (split view), for more room. Drag the panel's edge to make it wider.
- YACM starts the agent in a folder of its own (`ai-agent` in the data
  folder) with its instructions (`AGENTS.md`, `CLAUDE.md`, `GEMINI.md`) and
  YACM's MCP server set up for it; the agent may ask once whether to trust
  that folder.

## AI assistants (MCP)

An AI assistant on this computer, such as Claude Desktop or another program
that speaks the Model Context Protocol (MCP), can use your sessions through
YACM: find a device, open its session, run show commands and read what the
device printed. It works the way you would: in a tab you can see, logged in
by YACM.

- Turn it on in **Settings > AI > AI connector (MCP)** and add the
  configuration shown there to the assistant. For Claude Desktop, **Add to
  Claude Desktop** writes it into `claude_desktop_config.json` (on Windows
  also the copy the Microsoft Store version reads) and keeps the file as it
  was as `claude_desktop_config.json.bak`; quit Claude Desktop first, also
  from the tray or menu bar, and start it again afterwards. YACM then shows
  up among its tools. **Remove** takes it out again.
  The assistant starts `yacm mcp`, which passes its
  requests to the running YACM over a local socket with a token in your data
  folder. Nothing listens on the network.
- Each group decides what an assistant may do in its sessions (**Edit group
  and defaults > AI assistants may run**), and a session can decide for
  itself (**Edit > Connection > AI assistants may run**, also for many
  sessions at once with Edit all sessions in it): **Nothing** (the default; the sessions are not
  even listed, and the AI chat only reads the tab), **Show commands only** (show, display, get, ping, traceroute
  and commands that only read on Linux, macOS and Windows, such as `ps`,
  `df`, `top -b`, `ip route show`, `ss`, `ipconfig /all`, `route print` and
  PowerShell's `Get-…`; output filters after `|`; several of them joined
  with `;`; systemd tools with `--no-pager`; no redirection or
  substitution, and no options that change something, such as
  `ip link set` or `date -s`), or **other commands after I approve them**
  (each batch of commands is shown in a dialog and sent only when you click
  Send to the device). Subgroups inherit; team library sessions are never offered.
- The assistant never sees passwords or keys. Passwords and secrets in the
  output are masked as in session logs.
- One session at a time. Pagers (`--More--`) are answered by themselves; a
  command ends when the prompt comes back. The tab shows an **AI** mark while
  an assistant works in it, and you can type in it as usual.
- Every action (listing, opening, commands with what was decided) goes into
  `mcp-audit.log` in the data folder, one JSON line each, in UTC.
- Terminal sessions only: SSH, telnet, serial, IPMI and local ones (a shell
  on this computer, a Docker container, a Kubernetes pod); RDP, VNC and web
  sessions are not offered. In a local session the assistant runs commands
  on your computer, as you, so give it **Nothing** or approve each command
  unless show commands (`Get-…`, `dir`, `hostname` …) are all you want it to
  run there.
- **yacm_help** searches this guide, built into YACM in the version you
  run, so an assistant can answer questions about YACM itself: where an
  option is, how to set something up, why something does not work. It
  touches no session and works even when YACM is not running or the AI
  connector is off. The guide, the import and export guide and the security
  document are also offered as MCP resources (`yacm://docs/guide`).

## Team libraries

A team library is a JSON file (`"format": "yacm-team-library"`) that a team
keeps on a share, in a synced folder or in git. Right-click one of your groups
and choose **Publish as team library…**; colleagues add the file under
**Settings > Team libraries > Add a library**.

- Followers see the library at the bottom of the session list, marked *team*.
  Its sessions connect, filter, open in split view and take part in tags like
  your own, but cannot be changed; **Copy to my sessions** makes an editable
  copy. A personal session can use a library session as its jump host.
- **Logins** in a library are named placeholders such as "AD account".
  Everyone links each one to a credential profile of their own (profiles with
  the same name are linked automatically, and *New profile with my account…*
  makes and links one); an unlinked login asks when connecting. The sessions
  of the published group should therefore log in with a credential profile
  (*Edit group and defaults > Login*); publishing warns about sessions that use
  their own user name instead.
- The file is checked every few seconds and reloaded when it changes. A copy is
  cached in the data folder, so an unreachable share still shows the last
  version (marked *offline*).
- **Editing**: *Edit this library* makes your own copy of it (logins mapped to
  your profiles); change it like any group, then *Publish changes*. Publishing
  takes a lock file, refuses to overwrite a revision someone else published
  after your copy was made (unless you confirm), and keeps the previous file
  in `.yacm-backup` next to it (the last 10). Login IDs stay the same, so
  colleagues' links keep working.
- **Redirected sessions**: YACM remembers where each library session pointed
  when you last connected (`team-seen.json`). If the address, port, protocol
  or jump host, its proxy, agent or X11 forwarding or what it sends by itself
  (automation rules, anti-idle text) have changed since, it shows the old and the new state and asks
  before sending your login. Whenever a library changes (also while YACM was
  closed), a list shows what was added, removed or changed, and who published
  it. Give write access to the share only to the library editors.
- **Your login stays an answer to your device's login prompt**: saved
  commands from a library never send `<PASS>` (and `<USER>` only as a line of
  its own). An automation rule from a library sends `<USER>` or `<PASS>` only
  as its whole answer with Enter, at a prompt written as plain text that ends
  like a user name or password prompt (`Password:`, `Username:`, `word:`,
  or `password for <USER>:` for sudo, where `<USER>` is your own user name),
  matched as plain text at the very end of the output after a moment of
  quiet (the same words in a banner, a log line or a file on screen do not
  count), and only while the rules before it sent
  nothing but logins and a few harmless commands (`enable`, `su`,
  `terminal length 0` …): after a rule that sends anything else (`telnet …`,
  `copy … scp://…`), login answers are skipped, so a library cannot make a
  device ask for your password on someone else's behalf. Library rules,
  saved commands and anti-idle texts never send control characters, and a
  library rule waits at most 30 seconds. *Copy to my
  sessions* switches such rules off and leaves such commands out.
- **Never in a library**: passwords, passphrases, key files and certificates,
  local commands (they would run on colleagues' computers), log folders,
  hidden automation values, proxy logins and agent and X11 forwarding. A library read from a file is cleaned of these
  again. A command library folder can go along (read-only in the command
  palette).
- Team members can run different YACM versions: a library published with a
  newer YACM can be used, but not edited or replaced, so nothing in it is lost
  for colleagues on the newer version.

## Your data

Sessions, credential profiles, commands and settings (`sessions.json`), the
vault (`vault.json`), trusted host keys (`known_hosts`) and session logs
(`logs`) are kept in one folder: `%AppData%\YACM` (Windows),
`~/Library/Application Support/YACM` (macOS) or `~/.config/YACM` (Linux).
The zip and the Microsoft Store version on Windows share this folder.
Uninstalling YACM, from the Store or otherwise, leaves it in place, so the
sessions and the vault are still there after a reinstall; to remove them,
delete the folder (and a data folder you chose yourself, if any).

- **Another folder**: Settings > Data and backups > *Change…* moves
  everything to another folder (another disk, a synced folder, a network
  share). The files are copied and checked before they are removed from the
  old folder; a folder that already has YACM data can be used as it is, or
  replaced (the old files are kept in a backup folder). YACM restarts to use
  the new folder. The default folder keeps a small `location.json` that points
  to it.
- If the chosen folder cannot be reached at start (disconnected disk, no VPN),
  YACM changes nothing and offers to try again, choose another folder or use
  the default one.
- **Two computers**: a `yacm.lock` file marks the folder as in use. YACM on a
  second computer opens it read-only and says who has it open; *Open anyway*
  exists for a computer that crashed. Starting YACM twice on one computer
  brings the open window to the front.
- **Backups**: sessions, profiles, settings, the vault and trusted host keys
  are copied into `backups` automatically (at most every 10 minutes while you
  work) and before imports, deleting, editing many sessions at once and
  changing the master password. The newest 10 and one from each of the last
  14 days are kept. Settings > Data and backups > *Backups* lists them;
  *Restore* saves the current state first, puts the backup back and restarts
  YACM. After a change of the master password the vault copies in the
  backups are encrypted with the new one, so the old password opens none of
  them.
- **Export and import** in YACM's own `.yacm` format, for backups, moving to
  another computer or sharing with colleagues; passwords only under a separate
  export password ([format](import-export.md#the-yacm-export-format)).
  On a new computer, *It is my own export: take all settings* brings the
  saved commands, team libraries, NetBox and security settings along too.
  *Leave out user names and logins* writes no user names, credential
  profiles, key files or passwords: for handing sessions to a colleague, who
  sets their own login afterwards.
- **Portable use**: an empty file named `yacm.portable` next to the program
  keeps everything in a `yacm-data` folder beside it (USB stick).
  `YACM_DATA_DIR` sets the folder too; both take precedence over the setting.
- The default folder also keeps what belongs to this computer: the window
  placement, the sessions to reopen and `yacm.log` (plus `crash.log` if the Go
  runtime ever crashes). The window opens inside the visible part of the
  screen (never under the Windows taskbar) and remembers its size and
  position; Settings > General can reopen the sessions of last time.
- **Application log** (`yacm.log`, rotated at 1 MB): starts, failed
  connections and imports, errors and crashes, never passwords or session
  contents. Settings > About > *Copy diagnostics* puts versions, a few
  settings and the end of the log on the clipboard for a bug report.
- **Updates**: YACM never updates itself. Installed with Homebrew
  (`brew install --cask yacm-app/tap/yacm`), it is updated there; the Linux
  .deb and .rpm packages add the YACM package repository (pkg.yacm.app), so
  `apt upgrade` or `dnf upgrade` update them; the zip and tar.gz versions are
  replaced with the new download. The data folder stays as it is. An update check that asks GitHub once a day
  whether a newer version is out is off by default and only switched on in
  Settings > General; only that question is sent. Settings > About checks by
  hand.
- **Files from other versions**: new versions only add to the file formats.
  Settings, sessions and sections a newer YACM wrote into `sessions.json` are
  kept when an older one saves it. A session of a connection type this version
  does not know yet stays in the list, greyed and marked *newer YACM*, and
  cannot be opened or edited until YACM is updated. Importing a `.yacm` file
  from a newer YACM brings in what this version understands.
- On Linux YACM keeps a menu entry for itself
  (`~/.local/share/applications/yacm.desktop` and its icon), so the dock and
  the application list show the YACM icon; it follows the program when you
  move it, and an entry you wrote is left alone. Once the .deb or .rpm
  package is installed, the package's entry is used and YACM removes its own.
- On Linux with the NVIDIA driver, YACM turns off WebKit's DMA-BUF renderer,
  which leaves the window blank there (`WEBKIT_DISABLE_DMABUF_RENDERER=0`
  keeps it). If the window is still blank or flickers, for example in a
  virtual machine, start YACM with `WEBKIT_DISABLE_DMABUF_RENDERER=1` or
  `WEBKIT_DISABLE_COMPOSITING_MODE=1`.

## Security model

The full picture for security officers and auditors is in
[security-compliance.md](security-compliance.md); vulnerabilities are
reported as described in [SECURITY.md](../SECURITY.md).

- Secrets (passwords, key passphrases, hidden expect values) live only in
  `vault.json`, encrypted with **AES-256-GCM**; the key is derived from your
  master password with **Argon2id** (t=3, m=64 MiB, p=4, RFC 9106). A vault
  made with PBKDF2-HMAC-SHA256 (at least 600,000 iterations) opens too. The
  file header is authenticated, so the key derivation parameters cannot be
  downgraded. The vault is never written in clear text.
- With Windows Hello or Touch ID turned on, the vault key is kept on that
  computer only: on Windows encrypted with DPAPI for your user in
  `quick-unlock` in the local data folder, on macOS in the login keychain
  (this device only). Hello or Touch ID confirms every use. Turning it off
  deletes the key; a new master password makes the kept key useless.
- `sessions.json` holds no secrets and can be backed up or put under version
  control. Team library files hold no secrets either and cannot make YACM run
  local commands.
- YACM sends no telemetry; the update check is off unless you switch it on.
- Several programs store passwords so that anyone with their configuration
  file can decrypt them; the importers rely on exactly that. After importing,
  delete the old configuration files.
- Session logs are plain text; secrets in device configurations are masked in
  them by default.
- The interface runs with a strict Content Security Policy, loads nothing from
  the network, and opens links only on Ctrl+click.
- File servers run only while switched on (and stop after 15 minutes without
  transfers by default), serve their own folder without `..` escapes and
  without folder listings unless switched on, and the SCP/SFTP server only
  copies files (no shell; over SFTP nothing can be renamed or removed, and no
  folders made). TFTP and HTTP have no login: use them on lab and
  management networks, or limit the allowed addresses.
- File names from a device are used as plain names: a name with a path in it
  (`../../x`), or on Windows a device name such as `COM1` or `NUL`, is
  refused, so a download stays in the folder you chose.
- Links a device sends in its output open only on Ctrl+click, only for
  http(s), and after showing the address.
- Tunnels in a session from someone else's file (a `.yacm` import, a copy of a
  team library session) come switched off, and team library sessions never
  start tunnels by themselves: a port forward can expose this computer.
- The AI connector is off by default, listens only on a local socket that
  needs a random token from your data folder, offers only the groups you open
  to it, never hands out secrets, and writes every action to
  `mcp-audit.log`. Commands other than show commands are sent only after you
  approve them. AI access is never taken from someone else's file.

## Trying it without hardware

Each release has a separate demo download (`yacm-demo-device-*-windows.zip`,
`yacm-demo-device-*-macos.zip`, `yacm-demo-device-*-linux-amd64.tar.gz`;
YACM itself does not need it) with `yacm-demo-device` and `demo.yacm` (export password
`demo-export-pw`): example sessions with credential
profiles, a bastion, a group with defaults and login automation, all
pointing at the demo device.

The demo device is a small pretend router that listens only on 127.0.0.1:
SSH on 2222, SSH with old algorithms only (`diffie-hellman-group14-sha1`) on
2224 and telnet on 2323. Log in as `admin` / `cisco123`; the enable secret is
`secret`. It also works as a jump host for addresses on 127.0.0.1, so a session
on port 2224 (or the telnet one on 2323) can jump through the one on 2222.
After `enable`, `reload` drops every session and keeps the ports closed for 20
seconds (`-reload-time` changes it), to try reconnecting after a reload. It
takes IOS short forms (`sh ip int br`) and `| include`, `| section`,
`| begin`, `| exclude`, and has a small story to find, with the AI chat or by
hand: GigabitEthernet2 was shut down, as `show logging`, `show interfaces`
and the configuration tell, and `configure terminal` > `interface gi2` >
`no shutdown` brings it up. Its
`flash:` is a folder in the user cache folder (`-flash` changes it), with an
SCP server, `dir`, `show file systems`, `verify /md5`, `delete`,
`show tech | redirect flash:…` and `copy` to and from YACM's file servers.
Like Cisco IOS it takes one SSH channel per connection and closes the
connection with it (`-one-channel=false` turns that off). Its SSH host key is
kept in the user cache folder, so YACM does not warn about a changed key after
a restart.

## Shortcuts

Shortcuts are Ctrl+Shift+key on Windows and Linux (so Ctrl+C, Ctrl+W and the
like stay with the device) and Cmd+key on macOS:

| Action | Windows and Linux | macOS |
|---|---|---|
| Copy / paste | Ctrl+Shift+C / V | ⌘C / ⌘V |
| Close tab | Ctrl+Shift+W | ⌘W |
| Find | Ctrl+Shift+F | ⌘F |
| Type to many | Ctrl+Shift+B | ⌘B |
| Reconnect | Ctrl+Shift+R | ⌘R |
| Go to session | Ctrl+Shift+O | ⌘O |
| Saved commands | Ctrl+Shift+Space | ⌘K |
| Font size | Ctrl+Shift+Plus / Minus / 0 | ⌘+ / ⌘− / ⌘0 |
| Break | Ctrl+Break | ⌘. |
| Move a session to another pane | Ctrl+Shift+Alt+arrow | ⌘⌥+arrow |

## Not supported

Copying whole folders, resuming an interrupted SFTP transfer, importing from
Termius (its sessions live in the cloud account, with no documented export)
and "goto" jumps between expect rules (an import lists them in its report).
SFTP sessions from other programs are not imported, nor VNC sessions from Royal TS.

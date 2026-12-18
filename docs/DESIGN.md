# ESM design

This document describes how ESM (Echoes Server Manager) works and why. The
HTTP API is specified in [openapi.yaml](openapi.yaml).

## What ESM is, and what it is not

ESM is a manager for Echoes of Durinn dedicated servers on **one machine**.
It installs server builds, runs any number of server instances, restarts
them when they crash, updates them with automatic rollback, backs up their
worlds, and shows their state and logs. One service owns one folder (the
root) and everything in it.

ESM is not:

- a fleet manager: it does not coordinate several machines (several ESMs can
  sit behind one front end later);
- a firewall or network tool: it never opens ports or edits firewall rules;
- a game server: it only starts the real server program and watches it;
- a public web site: it listens on loopback by default and expects a TLS
  reverse proxy, or its own TLS, before it is reachable from elsewhere.

## Words

| Word     | Meaning |
|----------|---------|
| box      | The machine ESM runs on. |
| root     | The folder ESM owns (`--root`, `$ESM_ROOT`, default `~/durinn`). |
| build    | One version of the game server files, installed read-only under `builds/<version>/`. |
| instance | One configured game server: settings, data folder, backups. It runs one build at a time. |
| cluster  | A label that groups instances: stored, listed, and passed to the server as `-ClusterId=` (see [The real server](#the-real-server)). On its own it only groups servers. |
| Weave Data | The game's trade between the servers of one cluster: uploads and downloads of items, tames and characters, and, as a choice of its own, shared tribes. Off unless an operator turns it on for an instance (see [Weave Data](#weave-data)). |
| channel  | `live` or `test`. Every build and every instance has one, and an instance only runs builds of its channel. |

## Shape

- **One binary.** `esm serve` is the service. Every other `esm` command is a
  thin client of the service's HTTP API.
- **One API.** Everything the service can do is an endpoint under
  `/api/v1`. There are no private paths for the command line.
- **Three front ends.** The command line, the web page, and your own
  scripts with API tokens. The command line reaches the service
  over the unix socket `<root>/esm.sock` by default, or any ESM with `--url`
  and a token.
- **Standard library only.** No third-party Go modules.
- **Plain files.** State is JSON files under the root, written atomically
  (temporary file, sync, rename). Every file ESM writes in the root, and
  most it reads, goes through an `os.Root` handle on the root, so such a
  path can never resolve outside it; local build sources are read through
  one on the import folder. Plain paths are used for the socket and for
  creating the import folder, and for a few reads: the read-only checks of
  `esm doctor` and the config read without a running service, a server's
  status file, the save files a backup copies (each checked to be a
  regular file), the operator's TLS certificate and key files (`tls_cert`,
  `tls_key`, also those of `api_listener`), and the process checks under
  `/proc`.

The web page is plain HTML made by the service on the same origin as the
API (see [The web page](#the-web-page)); it may be rebuilt with
[Den](https://github.com/TriadStudios/Den) later. Unknown `/api/` paths
return the JSON 404 error.

## Folder layout

```
<root>/
  esm.json                     config
  esm.sock                     unix socket (only while the service runs)
  audit.log                    append-only audit log, one JSON object per line
  self-update.json             which rolled back self-update was reported
                               to the audit log (see "Trust")
  secrets/                     0700
    setup.json                 hash and expiry of the one-time setup code
    users.json                 users with PBKDF2 password hashes
    logins.json                when each user last logged in (a file of
                               its own, so older releases still read
                               users.json)
    tokens.json                API tokens (SHA-256 only)
    steam.json                 branch passwords of the Steam sources (0600)
    steam-web-api.json         the Steam Web API key that official instances'
                               Steam game server accounts are made with,
                               when it was set and last checked (0600)
    api-listener.key           key of the certificate ESM made for the API
                               listener (0600; only with api_listener and
                               no tls_cert of its own)
    api-listener.crt           that certificate (0600; a copy may be given
                               to clients to trust)
  steam/linux64/               the 64-bit Steam client libraries (put there
                               by the box owner; see steam_runtime_dir)
  builds/
    <version>/                 one installed build, read-only, shared by
                               every instance that runs it
      manifest.json
      .../steam_appid.txt      next to the server binary, when
                               steam_app_id is set
      ...
    .info/<version>.json       install time, file count, size
  instances/
    <name>/
      instance.json            settings
      revision                 the instance's revision, a number (none: 1)
      secrets.json             server and admin passwords and the tokens
                               (0600)
      steam-account.json       the Steam game server account ESM made for
                               it (an official instance): its Steam id and
                               when it was made and its token replaced; not
                               secret (the token is in secrets.json). A file
                               of its own, so older releases still read
                               instance.json
      weave-data.json          weave_data and share_tribes (0600; made the
                               first time either is turned on, none: both
                               off). A file of its own, so older releases
                               still read instance.json
      data/                    the server's own folder (-UserDir)
        Saved/SaveGames/...    its world saves (what backups copy)
        Saved/Logs/            the engine's log folder; the game's chat log
                               is Chat/chat-<UTC date>.log in it, one a day
        Saved/Crashes/         crash reports, if the server writes any
        Saved/Reports/         problem reports the game filed, if any
      logs/
        server.log             the server log (-abslog), new at every start
        server.previous.log    the log of the start before
      console.log              the server's stdout and stderr, new at
                               every start
      console.previous.log     the console output of the start before
      run/
        pid.json               process supervisor record
        state.json             last known state
        server-secrets.json    what the running server was started with
                               (0600; only while a server runs)
  backups/
    <name>/<id>/               save files and meta.json
    _clusters/<cluster>/<id>/  daily snapshot of a cluster's Weave Data
                               folder: cluster.tar.gz and meta.json (0600;
                               "_clusters" is never an instance name)
  clusters/                    0700, the folder the servers of a cluster
                               share (-ClusterDir), made at the first start
                               with Weave Data on
    <cluster>/                 the game's Weave Data folder of the cluster
                               (made 0700 by ESM, filled by the game:
                               cluster.key, the entries, ledger/, ...)
  steam-cache/
    <source>/app/              SteamCMD's install folder of the source's app
                               (kept, so downloads are deltas)
    <source>/home/             the home folder SteamCMD runs with
    <source>.state.json        build id last seen, when, last check, last error
    <source>.log               SteamCMD's output of the last run (masked)
  tmp/                         install work folders
```

## Configuration

`<root>/esm.json` is written with defaults on first start. Unknown fields
are refused, so typos are reported.

| Field                  | Default           | Meaning |
|------------------------|-------------------|---------|
| `listen`               | `127.0.0.1:8740`  | API address. Anything but loopback needs TLS. |
| `socket`               | `<root>/esm.sock` | Unix socket path, at most 107 bytes on Linux (103 on macOS), in a folder only the ESM account can write to. |
| `tls_cert`, `tls_key`  | (none)            | TLS certificate and key files. |
| `behind_tls_proxy`     | `false`           | Browsers reach ESM only through a TLS reverse proxy: the session cookie is marked Secure. |
| `public_hosts`         | (none)            | Further host names (`host` for any port, or `host:port`) the API and the page answer to; see [Logins and exposure](#logins-and-exposure). |
| `api_listener`         | (none: off)       | A second listener for the API alone, TLS only, for clients on other machines: `listen` (an IP address of the box and a port; required, no default), `all_addresses` (must be `true` for `0.0.0.0`, `[::]` or an empty host), `tls_cert` and `tls_key` (together, or neither for a certificate ESM makes; a relative path is taken from the root), `host_names` (`host` for any port, or `host:port`), `page` (default `false`: API tokens only). Never written by ESM; see [The API listener](#the-api-listener). |
| `build_import_dir`     | `<root>/imports`  | The only folder local build sources are read from (created 0700 at start; a relative path is taken from the root). |
| `game_ports`           | `7777-7786`       | Range for game ports. |
| `query_ports`          | `27015-27024`     | Range for query ports. |
| `supervisor`           | `auto`            | `auto`, `systemd` or `process`. |
| `backoff`              | `5s`, `5m`, `10m`, `5` | Crash restarts: `base`, `max`, `window`, `max_crashes`. |
| `stop_timeout`         | `120s`            | How long a stop waits for the server to exit after its one stop signal. ESM never sends a second one (see [Life cycle](#life-cycle)). |
| `ready_timeout`        | `120s`            | How long a start may take to become ready. |
| `keep_previous_builds` | `2`               | Previous builds per instance that pruning keeps. |
| `backup_save_wait`     | `2m`              | How long a backup of a running server waits for a world save. |
| `log_level`            | `info`            | `debug`, `info`, `warn` or `error`. |
| `steam_app_id`         | (none)            | The game's Steam app id (digits). Written to `steam_appid.txt` next to the server binary of every build installed from then on. No default; `esm doctor` warns while it is unset. |
| `steam_runtime_dir`    | `<root>/steam/linux64` | Folder with the 64-bit `steamclient.so` and `libsteamwebrtc.so`; put first on every server's `LD_LIBRARY_PATH`. A relative path is taken from the root. |
| `update_check`         | `true`            | Let the service look up the newest ESM release (at most every `update_check_every`, only while someone looks at the box, and at once when someone asks; see [Trust](#trust)). It never updates anything by itself. |
| `update_check_every`   | `5m`              | How often the service looks up the newest ESM release at most. At least `2m`; to stop looking, set `update_check` to `false`. Not written to the file unless set. |
| `steamcmd`             | `<root>/steamcmd/steamcmd.sh` | SteamCMD (`steamcmd.exe` on Windows). A relative path is taken from the root. |
| `steam_sources`        | (none)            | Steam apps builds come from: `name`, `app_id`, `branch` (empty for the default branch), `executable` (per system, a path inside the app's files), `default_map`, `channel`, `check_every` (default `15m`, `"0"` off, else at least `1m`). See [Builds from Steam](#builds-from-steam). |
| `keep_steam_builds`    | `3`               | Builds of each Steam source kept, the newest by build id. After each install from a source, its older builds that no instance uses are removed. At least `1`. |
| `log_retention_days`   | `90`              | Days the logs of game servers are kept: older ones are deleted (see [Log retention](#log-retention)). `0` keeps them for ever; at most `3650`; negative values are refused. Not written to the file unless set. |
| `cluster_snapshot_days` | `14`             | Days the daily snapshots of the clusters' Weave Data folders are kept; the newest of each cluster always stays (see [Weave Data](#weave-data)). `1` to `3650`. Not written to the file unless set. |

## Instances

| Field              | Meaning |
|--------------------|---------|
| `name`             | `^[a-z][a-z0-9-]{0,31}$`, fixed. It is in the folders ESM puts on the server command line, so a new name may not hold a name the engine searches that line for (see [Game settings](#game-settings)). |
| `display_name`     | Name shown to players (the server name); empty means the instance name. Set or changed, at most 63 bytes of UTF-8 (63 characters of plain ASCII); one of 64 bytes that an earlier version stored is kept (see below). Passed twice with the same value: as `-ServerName=` and as `-SteamServerName=`, the name for Steam's server list (see below). A change reaches a running server at its next start. |
| `cluster`          | Optional label (lower-case letters, digits and `-`). Passed to the server as `-ClusterId=<cluster>`, so a cluster set or changed follows the rules for values on the command line. It cannot be cleared while `weave_data` is on. |
| `weave_data`       | Weave Data for the server (default false): with a cluster, it is given `-ClusterEnabled=True` and `-ClusterDir=<root>/clusters`. Needs a cluster. Kept in `weave-data.json`, not in `instance.json`. See [Weave Data](#weave-data). |
| `share_tribes`     | Shared tribes across the cluster (default false): `-ClusterShareTribes=True`, only with `weave_data` on. A change that puts them in force needs `confirm_share_tribes` (they can wipe the server's tribes). Kept in `weave-data.json`. Admin only, like `weave_data`. |
| `channel`          | `live` or `test`; must match the build. |
| `build`            | Current build. Changed only by an update. |
| `map`              | Map to load; empty means the build's `default_map`. A start without either is refused (409 `no_map`). |
| `world`            | World (save) name; defaults to the instance name. |
| `ports`            | `game` and `query`. Picked from the ranges when not given. |
| `bind_ip`          | Where ESM checks that the ports are free and probes the query port; empty means all interfaces. It is **not** given to the server (no `-MULTIHOME`), which listens on every address: the box's firewall decides where its query port is reachable. |
| `max_players`      | 1 to 70, the most the game server takes (default 10). See below for a value stored by an earlier version. |
| `rules`            | Game settings; each becomes `-Key=Value` on the command line. The settings ESM knows by name are in [Game settings](#game-settings); other keys pass as they are. |
| `listed`           | Whether the server shows in the in-game server list (default: true for live, false for test); passed as `-ListInBrowser=True` or `False`. |
| `autostart`        | Start when ESM starts. |
| `restart_on_crash` | Restart after a crash, with back-off (default true). |
| `schedule.restart_at` | Daily restart times, `HH:MM` local time. |
| `backup.every`, `backup.keep` | Scheduled backups (0 is off) and how many backups to keep (default 10). |
| `limits`           | `memory_max` (like `8G`) and `cpu_quota_percent`; enforced by systemd only. |
| `extra_args`       | Extra server arguments, each starting with `-`. |
| `secret_delivery`  | How the server gets its passwords: `file` (default) or `command_line` (unsafe on a shared box). See [Passwords](#passwords). |
| `previous_builds`  | Builds this instance ran before, newest first. |
| `revision`         | Not a field of `instance.json`: a file `revision` beside it counts the stored changes of the settings, from 1; set by ESM, never by a request. See [Revision and If-Match](#revision-and-if-match). |

Rules and extra arguments may not repeat a switch ESM sets itself (ports,
names, `-SteamServerName` among them, passwords and tokens, the secrets
file, `-UserDir`, `-abslog`, `-ClusterId`, the Weave Data switches
`-ClusterEnabled`, `-ClusterDir`, `-ClusterDirOverride` and
`-ClusterShareTribes`, and so on), may not be `-MULTIHOME` (see
[The real server](#the-real-server)) or an
override of the engine's configuration files (`-ini:<File>:[Section]:Key=Value`,
`-iniFile=` and `-CustomConfig=`, which could change the ports, the
networking or the server's folders behind ESM's back), may not be
`-CmdLineFile=` (the engine would read more of its command line from that
file: switches ESM neither shows nor checks), and may not name a
secret (see [Passwords](#passwords)). A rule key or the name of an extra
argument set from now on has ASCII letters and digits only, and every
value follows the rules for values on the command line (see
[Game settings](#game-settings)).

The game server takes at most 70 players (it lowers a larger `-MaxPlayers`
to 70). A create, or a change of `max_players`, is held to 1 to 70. An
instance stored with more by an earlier version (which allowed up to 200)
loads and starts as before, with its value passed and the server using 70,
and carries the warning `max_players_above_game_limit` until its
`max_players` is changed. The default stays 10: ESM always passes
`-MaxPlayers`, and a small default suits a box that runs several servers. The command line is always built as an argument list, never as
a shell string, and ESM never writes it anywhere: not into its log, an
error, the state or an audit entry.

The server joins its arguments back into one command line and searches it
for switches, so separate arguments are no boundary. Every setting that
goes onto the command line (the display name, world, map, rule keys and
values, extra arguments) is refused with 422 `unsafe_argument` when it
holds a double quote, the name `MULTIHOME` in any case, or white space
followed by `-` and more (a lone ` - ` is fine; white space is what any
host of the server counts as such, see [Game settings](#game-settings)):
any of those could add a switch of its own. These three have held since
the first release, so they are checked for all settings of an instance
at every change of it, the stored ones too. What a value set from now on
may hold besides is in
[Game settings](#game-settings). The answer names the setting, never its
value. (A password or token is not held to the word `MULTIHOME`: the
switch is found by its name and `=` only, which no value on the command
line holds, and a refusal that named the word would give a part of the
secret away.)

The command line, in this order: the map, `-unattended`, `-Port=`,
`-QueryPort=`, `-ServerName=` (the display name, or the instance name),
`-SteamServerName=` (the same name), `-WorldName=`, `-MaxPlayers=`,
`-ListInBrowser=`, `-UserDir=<instance>/data`,
`-abslog=<instance>/logs/server.log`, `-ClusterId=` (with a cluster),
`-ClusterEnabled=True`, `-ClusterDir=<root>/clusters` and
`-ClusterShareTribes=True` (with Weave Data on, see
[Weave Data](#weave-data)), then the rules (`-Key=Value`, sorted by
key), the secrets file switch (or, in the compatibility mode, the password
and token switches), and the extra arguments.

The server name is passed twice. The game's Steam session code takes the
name it gives Steam from `-SteamServerName=`, not from `-ServerName=`;
only when the switch is absent does it fall back to `SteamServerName`
under `[OnlineSubsystemSteam]` in the engine's configuration. Both are
built the same way, each one argument (`-SteamServerName=Alpha EU` right
after `-ServerName=Alpha EU`), from the same value, which follows the
rules for values in [Game settings](#game-settings) once and so for
both; an empty name passes neither. The name counts twice in the length of the line. A
change of `display_name` reaches a running server at its next start
(`restart_required`), like every other setting.

The game cuts a name of 64 characters or more to 63 and writes a warning
to its log, and Steamworks limits a game server name to 64 bytes
including the terminator. So a display name set or changed has at most
63 bytes of UTF-8, which are at most 63 characters however they are
counted (63 characters of plain ASCII), a name the game does not cut; a
longer one is refused with 422 `invalid`, which names the limit and not
the name. An instance's name, which the server gets without a display
name, has at most 32 ASCII characters. A display name of 64 bytes, which
an earlier version took, keeps loading and starting and is passed as
stored, and it may be cut: the game cuts it to 63 when it has 64
characters (all of one byte), and what Steam shows for one of 64 bytes
with characters of more than one byte is not known. The instance carries
the warning `unsafe_stored_settings` naming `display_name`, takes other
changes (the name sent back unchanged), refuses a change to another name
of more than 63 bytes, and loses the warning when the name has at most
63 bytes.

No real server has run with `-SteamServerName=` yet, so two things are
not seen: that a name with a space arrives whole there (the same form
does for `-ServerName=`), and that the name then shows in the public
server list (see [The real server](#the-real-server)).

Ports: a new instance gets the first game/query port pair from the ranges
that no other instance uses and that can be bound right now (UDP and TCP).
Ports given explicitly are checked the same way, and all ports are checked
again before every start. The game port is reserved and given to the server
although the server opens no socket on it (players join through Steam's
relay); only the query port is reachable from outside.

### Revision and If-Match

`PATCH /instances/{name}` replaces the whole `rules` map (and every other
field it names), so a client that reads an instance, merges its change into
the rules and writes them back would overwrite a change made in between,
from the web page, the command line or another client. An instance has a
`revision` for that, and the two calls that change what is stored take an
`If-Match` that makes the change conditional on it.

- **The revision.** A whole number, 1 when the instance is made. Every
  stored change of the instance adds 1: a `PATCH` (one that sets nothing
  too, which stores the file as every `PATCH` does), a `PUT .../secrets`, a
  login token stored or cleared by `.../steam-token` (and so the making of an
  official instance, which starts at 2), and a switch of the build (an update, the roll back of one that did not
  get ready, an automatic update, the roll back of an unproven one).
  Reading, a refused change and a change of state (start, stop, a crash) add
  nothing. `GET /instances`, `GET /instances/{name}` and every answer that
  carries an instance show it as `revision`, and a request cannot set it (it
  is not a field of a create or a change, so a body that names it is refused
  as any unknown field).
- **Where it is kept.** In a file of its own, `instances/<name>/revision`
  (a decimal number and a line break), not in `instance.json`: that file
  keeps exactly the fields of the release before revisions, which refuses a
  field it does not know, so an older ESM put back (by the rollback of a
  self-update that did not come up, or by hand) still reads every instance.
  Such a release reads the files of an instance's folder it knows by name,
  and lists only the folders under `instances/`, so the extra file is
  invisible to it. A test reads every `instance.json` this release stores,
  after a change, secrets, an update and an automatic update, as that release
  does (a copy of its struct, unknown fields refused). No file is made with
  the instance: none is revision 1, and the first change writes 2. A file
  that holds no revision (ESM never writes one, it replaces the file whole
  and atomically) is read as 1, with a warning in the log.
  The file is written under the instance's operation lock, before the file
  the change is stored in (`instance.json`, `secrets.json`): a failure in
  between can only leave a revision that no change was made for, which makes a
  caller's condition fail, and never a change that no revision stands for.
  Going back to an older release and forward again works, but what the older
  one changes is not counted (see Known limits).
- **The tag.** `GET /instances/{name}` and the answers of `POST /instances`,
  `PATCH` and `PUT .../secrets` send the revision as a strong `ETag`
  (`"7"`). The secrets' answer has `revision` as well, as it carries no
  instance.
- **The condition.** `If-Match` is read on `PATCH /instances/{name}` and
  `PUT /instances/{name}/secrets`, and is opt-in: with no header, or `*`,
  the call is made as it always was (the last change wins). With one
  revision in double quotes (`"7"`) the call is made only if the instance is
  at that revision, else it is 412 with the code `changed`, a message that
  says the settings changed since they were read and which revision the
  instance is at (and which the call was made for), and nothing is done.
  Only that one strong tag is a condition: a list, a weak tag (`W/"7"`,
  which a proxy may turn a tag into, and which could never match under the
  strong comparison `If-Match` requires, so a client would be told to
  retry for ever), a header sent twice, an empty one, a number without
  quotes, a revision with a leading zero or none (`"0"`) or too long to be
  one are 400 `bad_if_match`. The kind is `fault.Precondition`.
- **Atomic.** `Manager.PatchIf` and `Manager.SetSecretsIf` take the
  instance's operation lock (the one every change of an instance's stored
  state holds: a change, a change of secrets, an update, a start, a stop),
  read the revision under it, compare, and write the file under the same
  lock. The writers that switch the build hold it as well, so no change can
  come between the check and the write, and of any number of changes made
  for the same revision at the same time exactly one is made; the others
  find the revision moved and are 412. What the instance shows is one
  state: its revision is shown in the same step as the settings it stands
  for (for secrets, once the secrets file is written, which a view reads
  after the revision), never before. A caller that read a revision together
  with the settings from before its change could otherwise merge into them
  and pass `If-Match` over that change. A change that waits for the lock
  behind a long operation (an update holds it for its whole run) finds
  the revision moved by that operation's build switch, and is refused if it
  was made for the revision read before.
- **The order of the checks.** The role of the route; for a token of the
  site role its limits on the body of a `PATCH` or a `PUT .../secrets` (403,
  see [The site role](#the-site-role)), which come before everything else
  about the call;
  the body (400); the form of `If-Match` (400); the instance (404); what the
  request holds that is wrong whatever the instance is (a `build` in a
  `PATCH`, 422 `invalid`; the length or the characters of a password or token
  in secrets, 422 `password_too_short` or `invalid`); the revision (412); then
  the change against the instance at that revision (422, 409: a value that
  breaks the rules for the command line, a password that occurs in a setting,
  `instance_running`, a port in use). So a field the site role may not change
  is refused with the same 403 whether `If-Match` is right, old, malformed or
  absent, and a refusal tells nothing about the revision. The checks that need
  nothing of the instance come before the revision because their answer would
  be the same after a read, and say nothing of it; the change is checked after
  it because it is checked against what is stored: a change for an old
  revision is not worth validating.
- **Who sends it.** The web page's settings form does (below, in [The web
  page](#the-web-page)). A website's panel reads, merges and writes with
  it (README: Changing a server's settings without overwriting a change).
  The command line does not: `esm secret` and `esm update` make their
  change as they always did, and each adds 1, so a panel that read before
  it is told.

## Game settings

The game server takes its settings as `-Key=Value` switches. Besides the
ones ESM sets itself (server name, world, player limit, listing, ports,
passwords), ESM knows the switches of the server builds by name, in one
catalog in the adapter
([`internal/gameserver/catalog.go`](../internal/gameserver/catalog.go)):
for each the key, a group, a type, the server's default, the allowed range
or values, a line of help, and a flag, `caution`.
The API serves it read-only (`GET /api/v1/game-settings`, every role), the
page makes its settings fields from it, and `esm game-settings` prints it.

Storage and transport do not change: an instance keeps its game settings
in `rules`, and each rule goes onto the command line as `-Key=Value`. A
setting that is not set is not passed, and the server uses its default.
A rule whose key is in the catalog is checked when it is set or changed:
by its type (`bool`: `True` or `False`, also `true`, `yes`, `no`, `1` and
`0` in any case; `int`; `float`, a plain decimal like `0.25`; `enum`, one
of its values in any case; `list`; `date`, `YYYY-MM-DD`; `string`) and by
its range, refused with 422 `invalid` naming the key and what it allows.
The server would clamp a number out of range or ignore a value it cannot
read; ESM refuses both instead. A value stored before (by an earlier
version, or by hand) is kept as it is until it is changed, and passed as
before, with two exceptions described below: an empty value, which is
left out, and a list, which is now passed with `, ` between its items. A
key that names a
catalog setting in another case (`motd`) is refused when set: the server
finds its switches without regard to case, and the catalog's spelling is
the one to use. Keys outside the catalog are passed as they are, as
before: a newer server build may take a setting this catalog does not
know yet.

The server's way of reading its command line shapes the checks. Its
launcher joins the arguments into one line, each after a space, and puts
an argument that holds a space (only the plain space counts) in double
quotes, after its first `=`. The server then looks a switch up as `Name=`
in that line: without regard to the case of ASCII letters (any other
letter must match exactly), only where the character before the name is
not an ASCII letter or digit, never between double quotes, and also
inside the value of another switch (`-MOTD=x,PvP=True` sets PvP). A
quoted value is read whole; any other value ends at the first `,`, `)` or
white space, and an empty one takes the next argument as its value. A
switch written alone (`-PvP` or `/PvP`, after white space) turns a
setting that is on or off on.

That is the engine's usual lookup, and not its only way:

- Some of its code finds `Name=` at the start of any word of the line
  without minding the quotes (the folder to load plugins from, `PLUGIN=`,
  is read that way), searches each argument for `-name=` before the line
  is joined (settings of its memory system on Linux, the trace switch),
  or cuts a switch out of the line as plain text. So a value with a space
  is quoted, but a name and `=` inside it is not out of reach.
- It searches the line, or each argument, for a few names as plain text
  with no `=` at all: inside quotes, in any case of their ASCII letters,
  and most of them in the middle of a word.
- What white space is, where it looks for a switch written alone and
  where it splits the line into arguments, the engine asks its host. A
  Linux host counts the ASCII ones (tab to carriage return, and the
  space). A Windows host counts more: U+0085, U+00A0, U+1680, U+180E,
  U+2000 to U+200A, U+2028, U+2029, U+202F, U+205F and U+3000. The
  launcher quotes nothing but an argument with a plain space, so a value
  with one of the others in front of `-PvP` is one unquoted value to ESM
  and the switch PvP to a server on Windows.
- It does not start at all with a command line of more than 16383
  characters (16-bit units: a character beyond U+FFFF counts twice), nor
  with an en dash (U+2013) anywhere on it, which it takes for a `-` spoilt
  on its way through a mail program.

So the checks look at how a value is built, not at which switch it names
(no list of names could know every switch of the engine): on the line,
the only `=` are the ones ESM writes after the name of a switch, each
switch once and each followed by the whole value ESM shows, and no value
holds what could start a switch. Every value an operator sets that goes
onto the command line follows the same rules: a rule value (of the
catalog or not), the value of an extra argument after its first `=`, the
display name, the world name, the map, and, with secret delivery
`command_line`, the passwords and tokens. A value set or changed

- **is not empty**: the way to the server's default is to leave the rule
  out (422 `invalid`), and an extra argument may not end in `=`;
- **has no `=`**, with a space or without: unquoted, the server would
  read a name before it as a switch of its own (`x;LOG=` sets the
  engine's `LOG`), and quoted, some of its code still would
  (`Hi PLUGIN=/tmp/x all` names a folder to load plugins from);
- **has no double quote**, which would turn the rest of the line inside
  out;
- **is printable text**: letters, marks, digits, punctuation and symbols
  of any script (the Unicode categories L, M, N, P and S), and the plain
  space. Refused are control characters (Cc); every white space of any
  host but the plain space (the list above, which holds all that Unicode
  calls white space, and U+180E), and with it every other space and the
  line and paragraph separators (Zs, Zl, Zp); format characters (Cf: zero
  width space and joiners, direction marks and overrides, the soft
  hyphen, the byte order mark); private-use code points (Co), surrogates
  (Cs) and code points Unicode has not assigned (Cn); and the en dash.
  These classes are refused whole, not by one host's table: what a host
  makes of such a character can change with its next release. The rule
  goes by the class, not by how a character looks: a letter or a symbol
  that shows as blank (U+3164, U+2800) is printable text and taken; no
  host counts it as white space. (An emoji that is newer than the
  Unicode tables ESM was built with, or one joined from several with a
  zero width joiner, is refused with them.)
- **has no space at its start or end**, and no space followed by `-` and
  more (a lone ` - ` is fine);
- **has a letter or digit before a `-` that a letter follows**: where the
  engine looks for the start of a name, anything but an ASCII letter or
  digit ends the word before. `well-met` and `Alpha-EU` are words;
  `-fast`, `x;-fast` and `[EU]-Alpha` could start a switch, and so could
  a `-` after a letter outside A-Z. A `-` before a digit (`-5`) or before
  a letter of another script is not held to this;
- **holds no `,` or `)` when it holds no space**: unquoted, the server
  would end it there. With a space it is quoted and read whole
  (`Welcome, traveller (and friends)`);
- **holds none of the names the engine searches for as plain text**, in
  any case of their ASCII letters and anywhere in the value.

Those names are: `-ansimalloc`, `-stompmalloc`, `-stomp2malloc`,
`-binnedmalloc` (and with it `-binnedmalloc2` and `-binnedmalloc3`),
`-mimalloc`, `-tbbmalloc`, `-libpasmalloc`, `-doublefreefinder`,
`-tracefullcallstacks`, `-basefromworkingdir`, `-envafterhere`,
`-zendisablecache`, `-zenenablecache`, `-zeninvalidatecache`,
`-zenusesimplejournal`, `-zennommappedstorage`, `-tracehost`, `ddpi:`,
`+connect`, `rail_debug_mode`, `metalshadervalidation`,
`metalapivalidation`, `steamsocketsrelays`,
`csv.targetframerateoverride`, `/nullrhi`, `/cleancrashreports` (the last
two are found as `/Name` after a space in a single argument) and
`analyticsdisablecaching`. They are the one thing here that is a list:
nothing in how a value is built keeps a plain-text search out, so ESM
knows these names one by one, from the source of the engine the server
builds are made with: the names its own runtime code and its Steam
plugins search for on a Linux or a Windows host, and a few of other
hosts. A name that a later engine, another plugin or the game itself
searches for is not among them until it is added (in the adapter, and in
the reader the tests use, `internal/testkit/cmdline`). The names the
engine searches for in the
same way with an `=` (`-sigdfl=`, `-vmapoolscale=`,
`-crashhandlerstacksize=`, `-filemapcachesize=`, `-trace=`, `PLUGIN=`,
`-LogCmds=` and others) need no list: no value holds `=`.

A rule key, and the name of an extra argument (`-Name` or `-Name=Value`;
`-Name:Value` and `-Name Value` are refused), set from now on has ASCII
letters and digits only: `x_PvP`, `Foo.LAN` and `Foo:Port` hold the
switches `PvP`, `LAN` and `Port`. No two rule keys or extra arguments may
name the same switch in any case: the server reads only the first. And
none may hold one of the names above unless it is that switch:
`-ansimallocx` would be read as `-ansimalloc`, while `-ansimalloc` or
`-vmapoolscale=2` as an extra argument is passed as what it is, and
shown. A map that starts with `/` needs a folder and a name
(`/Game/Maps/Name`): the server reads `/PvP` alone as the switch PvP. A
list is passed with `, ` between its items
(`-ChatBlockedWords=rude, ruder`), so a list of two or more items is
quoted whole; only plain spaces may stand around its items, and an item
may not hold white space, `=`, `)` or a double quote. The two addresses
(`AnnouncementsUrl`, `ProblemReportUrl`) must be base addresses, without
a query or a fragment (and without `=`). The words of a choice and of a
switch that is on or off are compared as the game compares them, without
regard to the case of ASCII letters only: `mask` is `Mask`, a word with a
letter that only Unicode folds onto an ASCII one is not. A value has at
most 256 characters, a list at most 2000. A refusal is 422
`unsafe_argument` (or `invalid` for a setting of the catalog) and names
the setting, never its value.

The name of an instance is not a value, but it is in the folders ESM puts
on the command line (`-UserDir=`, `-abslog=`, the secrets file), and it
is the server's name while the instance has no display name. A new
instance's name may not hold one of the names above (`x-ansimalloc`).
The other rules are not applied to it: of them, a name of lower-case
letters, digits and `-` could only break the one about a `-` before a
letter (`a--b`).

**The length of the line.** ESM counts the command line of an instance
the way the engine does: a space before every argument, the two quotes
around what holds a space, two for a character beyond U+FFFF, with
everything on it (ESM's own switches, the server name twice, the folders,
the map, the rules, the extra arguments and, with command-line delivery,
the secrets). A
create, a change or a new secret that would make it longer than 12000 is
refused with 422 `command_line_too_long`, which has the two numbers and
nothing of a value. 12000 is well under the engine's 16383 because what
starts the server may add to the line (a start script the name of the
game's project, say). ESM runs the program a build's manifest names and
does not know what it adds, so at a start it keeps 256 of the 16383 free
for that: it starts a server with a line of at most 16127, as ESM passes
it. 256 is a judgment (room for a project name and a few switches), not a
measurement.

A value stored before these rules (by an earlier version, or by hand) is
not checked again until it is changed, and ESM keeps passing it, with
two exceptions. ESM never passes a switch with an empty value, neither as
`-Key=` nor as the bare switch `-Key` (which turns a setting like PvP or
AllowNonSteamClients on). So an empty rule and an extra argument that
ends in `=` are left off the command line, and the service log names them
(rule keys, and extra arguments by position) at every start. And ESM does
not start a server whose command line would hold an en dash, with which
the engine stops at once (`Alpha - EU` as a display name stored by an
earlier version, with an en dash for the `-`): the start (or restart) is
refused with 409 `command_line_unsafe`, which names where the en dash is
(the setting as below, a secret by its field, or the folders of the
instance when ESM's root holds one) and never a value; the supervisor is
not asked. Any other stored value that breaks the rules, and with
command-line delivery a stored password or token that does, is passed as
it is; so is a stored rule key or extra argument that ESM now refuses
(`-CmdLineFile=`, an override of the configuration files) or that names
`-SteamServerName`, which ESM sets itself from this version on (it is
passed after ESM's own, so the server reads the server name), and the
instance then takes no other change until it is removed. The instance
carries the warning `unsafe_stored_settings`, and its
`unsafe_stored_settings` field names the settings: `name`,
`display_name`, `world`, `map`, `rules.<key>`, `extra_args.<position>`
(from 1), or the secret's field (`admin_password`, say), never a value.
Changing or removing them clears the warning (a name cannot be changed:
such an instance has to be made anew under another one). A stored
command line that is longer than 12000 characters stays as it is, with
the warning `command_line_too_long`; a change is taken as long as it does
not make the line longer. Up to 16127 the server is started as before and
the service log says that its line is long. Beyond that the engine may
stop at once, so ESM does not start the server (409
`command_line_too_long`). This version passes the server name a second
time, so every line is longer than an earlier version made it, by
` -SteamServerName=`, the name and, for a name with a space, its quotes
(at most 84 characters): an instance whose stored line was close to 12000
may now carry `command_line_too_long`, and one close to 16127 is now not
started. A shorter display name (it counts twice), or shorter rules or
extra arguments, bring it back.

**World rules apply at every start.** The game applies the settings of the
group "World rules" each time the server starts, not only when it creates a
world. A rule left empty is not passed: the game then uses its default, and
that replaces the value saved with the world. ESM does not edit a world's
saved rules. `LastWipe` is not a world rule: it is the date the server list
shows, and left empty the world keeps its own date, so it sits with the
identity settings.

The three tokens (`SteamLoginToken`, `AnnouncementsToken`,
`ProblemReportToken`) are secrets: they are never rules (their names look
like secrets and are refused there) and are kept with the passwords (see
[Passwords](#passwords)).

| Key | Type | Default | Allowed | Notes |
|-----|------|---------|---------|-------|
| **Identity and access** | | | | |
| `MOTD` | string | not set (the game's own welcome) | up to 256 characters | |
| `LAN` | bool | `False` | `True`, `False` | |
| `AllowNonSteamClients` | bool | `False` | `True`, `False` | caution: players without a Steam identity; not together with `AdminPlayerIds` |
| `AdminPlayerIds` | list | not set | SteamID64 numbers (or `net:` ids), up to 2000 characters | |
| `AdminLoginMaxAttempts` | int | `5` | at least 0 (0: no lockout) | |
| `AdminLoginLockoutSeconds` | int | `60` | 0 to 3600 seconds (0: no lockout) | |
| `BossSummonCooldownSeconds` | int | `0` | at least 0 seconds | |
| `LastWipe` | date | not set (the world's own) | YYYY-MM-DD, from 2000, not in the future | left empty keeps the date saved with the world |
| `SteamLoginToken` | secret | not set (the server logs on to Steam anonymously) | with the secrets (`steam_login_token`) | one per server; keeps its Steam id from start to start |
| **World rules** | | | | |
| `HarvestRate` | float | `1` | 0.1 to 1000 | |
| `XPRate` | float | `1` | 0.1 to 1000 | |
| `TamingRate` | float | `1` | 0.1 to 1000 | |
| `TamingBiteRate` | float | `1` | 0.1 to 1000 | |
| `HatchRate` | float | `1` | 0.1 to 1000 | |
| `MatureRate` | float | `1` | 0.1 to 1000 | |
| `MatingRate` | float | `1` | 0.1 to 1000 | |
| `CareRate` | float | `1` | 0.1 to 1000 | |
| `ImprintRate` | float | `1` | 0.1 to 1000 | |
| `DayLengthMinutes` | float | `60` | 5 to 240 minutes | |
| `StructureDecay` | bool | `True` | `True`, `False` | |
| `StructureDecayMultiplier` | float | `1` | 0.1 to 10 | |
| `PvP` | bool | `False` | `True`, `False` | |
| `PvPStructureDamage` | bool | `True` | `True`, `False` | |
| `OfflineRaidProtection` | bool | `False` | `True`, `False` | |
| `ORPActivationMinutes` | float | `15` | 0 to 1440 minutes | |
| `ORPStructureDamageTaken` | float | `0.25` | 0 to 1 | |
| `ORPTameDamageTaken` | float | `0.25` | 0 to 1 | |
| `ORPTurretDamageMultiplier` | float | `2` | 0 to 10 | |
| `Difficulty` | enum | `1` | `0` (Easy), `1` (Normal), `2` (Hard) | |
| `DeathDropMode` | enum | `Everything` | `Everything`, `InventoryOnly`, `Nothing` | |
| **Chat** | | | | |
| `ChatLog` | bool | `True` | `True`, `False` | |
| `ChatFilter` | enum | `Mask` | `Off`, `Mask`, `Drop` | |
| `ChatBlockedWords` | list | not set | words, up to 2000 characters | |
| **Announcements and reports** | | | | |
| `AnnouncementsUrl` | string | not set (no announcements) | http or https base address (no query) | |
| `AnnouncementsPollSeconds` | float | `30` | at least 10 seconds | |
| `AnnouncementsToken` | secret | not set | with the secrets (`announcements_token`) | falls back to the report token |
| `ProblemReportUrl` | string | not set (reports stay on the server) | http or https base address (no query) | |
| `ProblemReportToken` | secret | not set | with the secrets (`problem_report_token`) | |
| **Weave Data (cluster)** | | | | only with Weave Data on (see [Weave Data](#weave-data)) |
| `ClusterItemUploadExpirySeconds` | int | `86400` | 0 to 315360000 seconds (0: never) | |
| `ClusterTameUploadExpirySeconds` | int | `86400` | 0 to 315360000 seconds (0: never) | |
| `ClusterCharacterUploadExpirySeconds` | int | `0` | 0 to 315360000 seconds (0: never) | |
| `ClusterTameReuploadCooldownSeconds` | int | `0` | 0 to 31536000 seconds | |
| `ClusterMaxUploadedItems` | int | `50` | 0 to 10000 stacks | |
| `ClusterMaxUploadedTames` | int | `20` | 0 to 1000 tames | |
| `ClusterPreventUploadItems`, `ClusterPreventUploadTames`, `ClusterPreventUploadCharacters` | enum | `False` | `True`, `False` | |
| `ClusterPreventDownloadItems`, `ClusterPreventDownloadTames`, `ClusterPreventDownloadCharacters` | enum | `False` | `True`, `False` | |
| `ClusterNoDownloads` | enum | `False` | `True`, `False` | |
| `ClusterExpiredKeepDays` | int | `30` | 1 to 3650 days | |
| `ClusterArchiveKeepDays` | int | `30` | 1 to 3650 days | |
| `ClusterCharacterHistory` | int | `5` | 0 to 100 versions | |
| `ClusterUploadCombatLockoutSeconds` | int | `0` | 0 to 86400 seconds | |
| `ClusterUploadSaveMinGapSeconds` | float | `5` | 0 to 600 seconds | |
| `ClusterUploadHoldSeconds` | int | `0` | 0 to 604800 seconds | |
| `ClusterUploadHoldScope` | enum | `Foreign` | `Foreign`, `All` | |
| `ClusterAcceptUploadsFrom` | list | `*` | server keys (GUIDs) or `*`, up to 2000 characters | |

The on-off settings of Weave Data are enums of `True` and `False`, not
bools: the game reads only `True`, `False`, `1` and `0` there, not the
`yes` and `no` a bool of the catalog takes. The switches that turn Weave
Data on, name its folder and share tribes are not in the catalog: they are
ESM's own, set from `weave_data` and `share_tribes`.

The game also has settings with no switch at all (they live only in a
world's save or the build's own configuration files); ESM cannot set
those per instance.

## Passwords

An instance has two passwords: the server password (needed to join) and
the admin password. It may also have the game's three tokens, the Steam
login token, the announcements token and the problem report token (the
game settings `SteamLoginToken`, `AnnouncementsToken` and
`ProblemReportToken`), which are secrets too and travel exactly like the
passwords. All five are set with
`PUT /api/v1/instances/{name}/secrets` (the page's write-only fields and
`esm secret` use it) and nowhere else, stored in `secrets.json` (0600) and
never returned: the API only says whether each is set. A change reaches the
server with its next start.

A token has 8 to 256 characters of printable ASCII without white space,
`"`, `,` or `)` (422 `invalid`): in the compatibility mode it goes onto the
command line, where the server would end it at `,` or `)`; there it
follows the other rules for values too (see below). Like a password
it may not occur in a setting (422 `password_in_settings`), it is masked
wherever the output filter masks passwords, and a switch whose name holds
`token` has its value masked like a password switch.

The Steam login token is a game server login token made on Steam, one per
server (32 hex digits today, which the rules above take). With it the
server logs on to Steam as the same server at every start, and so keeps
its Steam id; without it the server logs on anonymously and gets a new id
at each start. ESM hands it to the server, under the key
`steam_login_token` in the secrets file or as `-SteamLoginToken=` in the
compatibility mode; what the server does with it is UNCONFIRMED on a real
host (see [The real server](#the-real-server)). It is set by hand with
`PUT .../secrets`, or made by ESM itself: see
[Official instances and Steam game server accounts](#official-instances-and-steam-game-server-accounts).

A password has at least 8 characters (422 `password_too_short`; a choice
made for now, it can only be raised later). A password may not occur, in
any case, in a setting of its instance that every role sees and the server
may print: the name, display name, world, map, cluster, a rule key or value,
or an extra argument. Setting such a password, or changing a setting so
that it holds one, is refused with 422 `password_in_settings`, which names
the password (server or admin) and the setting, never the value. The output
filter (below) masks passwords, so such a setting would show as a mask and
give the password away.

### In a file (the default)

Before each start ESM writes the passwords to
`instances/<name>/run/server-secrets.json` and gives the server one switch
that names the file, `-SecretsFile=<absolute path>`. The file is one JSON
object on one line, UTF-8:

```json
{"server_password":"...","admin_password":"...","announcements_token":"...","problem_report_token":"...","steam_login_token":"..."}
```

A secret that is not set is left out; with none set the file is `{}`.
The file has mode 0600 inside folders with mode 0700, is written afresh at
every start, and is removed once the server has stopped: after a stop, a
crash, a failed start, or at the next ESM start that finds the server gone.

So with this way no password is on a command line, and nothing the server
repeats from its command line holds one. There is nothing to scrub: the
process list, the server's log and output, and everything ESM says have no
password in them to begin with.

**The game server reads the file.** Its source (the
`DurinnServerSecrets` reader that came with EchoesOfDurinn#571) takes
`-SecretsFile=<absolute path>` and the five members above, and does not
start on a file it cannot use. That is read from the game's source; ESM's
own tests run a fake server, and no real host has yet been seen taking its
passwords from the file. A server build from before the reader does not get
the passwords and runs *without* them. ESM cannot prevent that, but it
shows it: the server's status file says which passwords and tokens the
server took (`server_password_set`, `admin_password_set`,
`announcements_token_set`, `problem_report_token_set`,
`steam_login_token_set`, never the values), and an instance whose running
server does not confirm the passwords and tokens that are set carries the
warning `secrets_unconfirmed`. Such an old build needs the compatibility
mode below.

### Official instances and Steam game server accounts

An official server logs on to Steam with a game server login token of its
own, made on the Steam account that owns the game. ESM makes and keeps
those itself, with the box's Steam Web API key.

- **The key.** A box-level secret: `PUT /api/v1/steam-api-key` (or
  `esm steam-api-key set`, which reads it from standard input) checks it
  with one call to Steam (`GetAccountList`) and keeps it only when Steam
  takes it (422 `steam_key_refused` when Steam refuses it, 422
  `steam_failed` when it cannot be checked), in
  `secrets/steam-web-api.json` (0600). The check is made without holding
  the key's lock; a set or clear by another call in the meantime makes it
  store nothing (409 `steam_api_key_changed`), so a clear is never undone by
  a set that started before it. `GET` (`esm steam-api-key status`)
  says whether one is set, when it was set and last checked, and
  `steam_app_id`; never the key. `DELETE` (`esm steam-api-key clear`)
  removes it, with no call to Steam: the accounts made with it stay. All
  three are an admin's alone; the site role gets 403. The key is never
  logged, written to the audit log, put in an event, an error or an answer.
- **The calls.** `internal/steamweb`, over HTTPS to
  `https://api.steampowered.com/IGameServersService/<Method>/v1/`, and the
  key never in a URL, so no error that repeats a URL can carry it.
  `GetAccountList` is a GET with no body and nothing in the query, its key
  in the `x-webapi-key` request header: Steam answers a POST to it with 405
  (seen with a real key, 2026-12-13, when a GET with the header listed the
  accounts). `CreateAccount`, `ResetLoginToken` and `DeleteAccount` are
  POSTs with a form-encoded body that holds the key and the call's fields
  (Steam answers such a POST with a bad key 403, so it takes the method;
  with a real key they are UNCONFIRMED, as they change accounts and no
  test has called them). The test stand-in answers the wrong method of
  each with 405: as Steam does for a POST to `GetAccountList`; what Steam
  answers a GET to the other three was not tried. The methods: `CreateAccount` (appid `steam_app_id`, memo
  `esm:<instance>@<host name>`, at most 64 bytes) answers the account's
  `steamid` and `login_token`; `ResetLoginToken` a new `login_token`;
  `DeleteAccount` nothing; `GetAccountList` the account's game server
  accounts. An answer that is not 200, has an `X-eresult` other than 1, has
  no `response` object or lacks a field the call needs is an error
  (`steam_failed`, with Steam's result code); 401 and 403 are
  `steam_key_refused`. Answers are read up to 4 MiB, redirects are not
  followed, a call has 20 seconds, and no answer text ever reaches an error
  or a log (`GetAccountList` lists every account's token). The address is
  fixed: another is taken only in a test binary (the tests run a TLS
  stand-in of the Web API), and nothing in `esm.json` sets one.
- **An official instance.** `POST /api/v1/instances` with
  `"official": true` (`esm create ... --official`) needs the key and
  `steam_app_id` (409 `steam_api_key_not_set`, `steam_app_id_not_set`,
  checked before anything is made). ESM makes the instance as any other,
  then, holding its life-cycle lock, has Steam make the account, writes
  `instances/<name>/steam-account.json` (the Steam id, when it was made) and
  stores the login token as the instance's `steam_login_token`, a change of
  secrets (so the instance starts at revision 2). When Steam does not make
  the account, the new instance is removed again. When the account is made
  but cannot be stored, ESM deletes it with Steam and removes the instance
  (422 `steam_account_not_stored`); when Steam does not delete it either,
  the error names its Steam id, to delete by hand: it is never left
  behind unsaid. The instance shows `steam_account` (`steam_id`,
  `created_at`, `token_reset_at`) and its status `steam_id` and
  `steam_login_token_set`, never the token.
- **The token later.** `POST /api/v1/instances/{name}/steam-token`
  (`esm steam-token <name> create|replace`) makes an account for an
  instance without one, or has Steam replace the token of the one it has
  (the old token stops working at once); the new token reaches the server
  at its next start. `DELETE` (`esm steam-token <name> delete`) has Steam
  delete the account, then removes its record and clears the token; when
  Steam does not delete it nothing is changed, so it can be tried again. A
  token set by hand, with no account ESM made, is only cleared by `DELETE`,
  and replaced by a new account's token by `POST`. The site role may do
  both, on purpose: the website runs the servers and decides their tokens,
  so a token an admin set by hand is not protected from it.
- **Deleting an instance** with an account has Steam delete the account
  first. When that fails (Steam down, no key any more), the instance is
  still deleted, and the answer's `steam_account` says the account was not
  deleted, its Steam id and why; the audit log gets an entry of its own
  (`instance.steam_account.delete`, not ok, with the Steam id), and the
  service log a warning. `esm delete` prints it as a WARNING. When the
  record of the account (`steam-account.json`) cannot be read, the delete
  still goes on; the answer says an account may be left in Steam without
  knowing which (`steam_id` ""), and names the memo to look for.
- **A delete races nothing.** Every call that changes an instance takes its
  life-cycle lock and then checks that the instance is still the one its
  name lists: a start, stop, restart, update, backup, restore, change,
  secrets or token call that waited behind a delete (which holds the lock
  while Steam answers, up to 20 seconds) gets 404 and does nothing, so no
  server is launched for a deleted instance and its folder does not come
  back.
- **An older ESM orphans the accounts.** A release from before official
  instances, put back by the [rollback of a self-update](#trust) or by
  hand, knows nothing of `steam-account.json`: it deletes an official
  instance without asking Steam to delete its account, and says nothing.
  The account and its token are left in Steam (look for the memo
  `esm:<instance>` in the game server account list); while such a release
  runs, delete official instances with the newer one, or by hand on both
  sides.
- **What stays open.** The POSTs above against the real Web API, and that
  a server given the token logs on with it (see
  [The real server](#the-real-server)), are UNCONFIRMED. See also
  [Known limits](#known-limits): no reconciliation with Steam, no limit on
  how many accounts are made.

### On the command line (compatibility mode)

`secret_delivery: "command_line"` passes the passwords as the server's
own `-Password=` (join) and `-AdminPassword=` switches instead, and the
tokens as `-AnnouncementsToken=`, `-ProblemReportToken=` and
`-SteamLoginToken=`. The server
looks each up as `Name=` without regard to case, and only where the
character before the name is not a letter or digit, so `-ServerPassword=`
(which ESM sent before) never reached it as the join password. It is off
unless an admin sets it for an instance in so many words, at create or
with a change. (The secrets file is written in this mode too. The server is not
told about it; it is ESM's record of what the running server was started
with, and goes when the server has stopped.)

In this mode a password or token is a value on the command line like any
other, and follows every rule in [Game settings](#game-settings): no `=`
and no double quote; printable characters and the plain space only (no
control character, no other white space, no character that does not
show, no en dash); no space at either end or before `-`; a `-` before a
letter only after a letter or digit; without a space no `,` or `)`; and
none of the names the engine searches for as plain text. So
`adm;Password=joinme` cannot be a password here (the server could read
`joinme` as the join password), and neither can `join me, friend=yes`,
while `join me, friend` can. Setting such a secret on an instance in this
mode, and changing an instance to this mode while it holds one, is
refused with 422 `unsafe_argument`; the answer names the secret
(`admin_password`, say) and the rule it breaks, never the value and
nothing the value holds: not the name it holds either, when that is the
rule. With the secrets file a password may be anything, as before. A
secret stored before these rules on an instance in this mode is passed as
it is, and named in the warning `unsafe_stored_settings`; one with an en
dash keeps the server from starting (409 `command_line_unsafe`, which
names the secret's field and nothing it holds). The secrets
count for the length of the command line in this mode (422
`command_line_too_long`).

**It is unsafe on a shared box.** Every account on the machine can read
the command line of a running process, and the server writes its command
line into its own log and output, which stay on disk. ESM says so wherever
such an instance shows: the instance carries the warning
`secrets_on_command_line`, `esm create`, `list` and `status` print UNSAFE,
`doctor` and the box facts name the instances, and the service log warns
at every start.

What ESM does about it is not masking. While an instance is set to
`command_line`:

- the `read` role gets none of its server output: `GET .../logs` answers
  403 with the code `hidden_unsafe_secrets`, for both sources, and its
  `log` events are not sent to that role;
- the `read` role gets a fixed notice in place of every state reason of the
  instance (a reason can repeat what a server or a tool said): in the
  instance, its status, the list and its `state` events;
- `operator` and `admin` see the output and the reasons. The output filter
  (below) masks the passwords it knows in the output and in start errors,
  without any promise.

This is decided when an event is published and stays with the event: a
client that asks later for remembered events gets the same.

Going back to `file` is refused while the server runs (409
`instance_running`). With the server stopped, the change first sets the
output files aside, because they hold the command line: the console output
and the server log, each with the one of the start before, get the suffix
`.unsafe`, replacing what was set aside before. It also replaces the state
reason. ESM never shows the files set aside; they go when the instance is
deleted, or with [log retention](#log-retention). From then on the read role
sees the instance's output again, and there is no password in it.

The compatibility mode does not make the passwords safe. Whoever can list
processes on the box can read them while the server runs, and whoever can
read the instance's files can read them in its logs. The mode is there
only until the game server reads its passwords from the per-instance
secrets file, and is removed then.

### No side doors

Rules and extra arguments are shown to every role and go on the server
command line, so no secret belongs there. A rule key, or the switch name
of an extra argument, is refused with 422 `looks_like_secret` and a pointer
to `PUT .../secrets` when it

- has any character that is not plain ASCII (a letter from another script
  can stand in for one of the words below), or, compared without case and
  without `_`, `-` and `.`,
- contains `password`, `passwd`, `passphrase`, `pwd`, `secret`, `token`,
  `apikey`, `privatekey` or `credential`,
- ends with `key` or `pw`, or
- has a word that starts with `pass` or is `pw`. Words are split at
  anything but letters and digits, at a change from small to capital
  letters, between letters and digits, and before the last capital of a
  run of capitals followed by a small letter.

The switch name of an extra argument is what follows its dashes, up to
`=`, `:` or white space; every run of letters, digits, `_`, `.` and `-`
before the `=` is checked for the words as well. So `JoinPassword`,
`Rcon_Pwd`, `ApiKey`, `AdminKey`, `AuthToken`, `ServerPass`, `SERVER_PASS`,
`Passw0rd`, `RconPw`, `AdminPW` and `-Section:Game:JoinPassword=x` are
refused, while `Difficulty`, `Keyboard`, `KeyBindings`, `Compass`,
`BypassLimit` and `Pwned` pass. The rule would rather refuse too much:
`Hotkey` ends with `key`, and `Passive` (a word starting with `pass`) is
refused on purpose, since it cannot be told apart from a password switch by
its name. A name in one case without separators has no words, so
`serverpass` passes (`serverpassword` and `rconpw` do not). Which switches of the real server take
secrets is not known yet; a name that is refused wrongly gets an exception
in the adapter. A refusal never repeats a value: an extra argument is named
by its position, a rule by its key.

### The output filter

ESM still filters what a server wrote (log tails and `log` events) and
what a supervisor's tool printed (start errors). It masks the passwords and
tokens now set and the ones the running server was started with, in the
forms they take on the way (as they are, with systemd's doubled `$`, JSON
and Go quoting); the value of anything that looks like a password or token
switch (`-...Password=`, `-...Token=`, up to the next switch) or a password
pair (`password=`); and API tokens. A command line that a supervisor's tool repeats whole is cut out of
its message.

This is a second line of defence, for a server that prints a password
itself. It is not the guarantee, and it has limits: a value shorter than 4
characters is not masked as text (passwords set now have at least 8); a value the server prints in another
shape (in upper case, split up) is not recognised; and a mask shows where a
value was, so a password that is an ordinary word of the output can be
guessed from the masks. What ESM says itself (state reasons, errors) holds
no password and is never matched against one.

## Life cycle

States: `stopped`, `starting`, `running`, `stopping`, `crashed`, `failed`,
`updating`. The state, a reason and timestamps are kept in memory, written
to `run/state.json` and published as events.

**Start.** ESM checks the build, the map and the ports, writes the secrets
file, moves the last server log to `logs/server.previous.log` (every start
begins a new log), builds the command line, and asks the supervisor to start
the server: with the build's top folder as its working folder and the Steam
runtime folder first on `LD_LIBRARY_PATH`. The instance is `starting` until
it is ready. A start returns once the server is launched; with `wait=true`
(the command line always waits) it returns once the server is running or has
failed.

**Ready.** The first of these sources that confirms wins, checked in this
order: (1) the server's status file, written by the process that is running
now, says `ready` (a real server writes none today); (2) the server log has
the ready line; (3) the query port answers ESM's probe. If none confirms
within `ready_timeout`, ESM stops the server and the instance is `failed`.

The probe speaks A2S_INFO, the public Source server query protocol, which
the real server answers on its query port: the request (`0xFFFFFFFF 'T'
"Source Engine Query\0"`), the challenge step (a `0x41` reply is answered
by sending the request again with its 4-byte challenge, at most twice), and
the `0x49` info reply, of which ESM reads the name, map, players and max
players. Every field is bounds-checked; a reply longer than one packet,
split over packets, cut short or of another type is no answer. The probe
asks the instance's `bind_ip`, or 127.0.0.1 when that is empty, and is
bounded by a short timeout (200 ms by default). It is also how a server
that ESM finds running at its start is checked again.

The query port is UDP, so a request or its reply may be lost. A request
that gets no reply is sent again, as clients of the protocol do, after a
quarter of the time the query has (at least 50 ms, at most 250 ms), until
that time is up; every copy sent allows one more challenge reply, since a
slow server answers each of them. The same goes for the query ESM makes
for the player count before an automatic update (one second).

The ready line is the server saying it registered its dedicated session
(`[SESSION] Dedicated session '<name>' registered (map <map>, <n> slots)`):
from then on it is in the server list and can be joined. The Steam logon
line comes a moment earlier but is not taken: logged on without a session,
the server cannot be joined yet. Backups wait for a world-saved line: the
server wrote its save (`Wrote save ...`, at start, at every autosave and at
a stop) or confirmed its last write at a stop (`... Synchronous write after
the flush succeeded.`). The logon line names the server's Steam id, which
is new at every start of a server without a Steam login token; ESM shows
it in the instance's `live` view while the server runs and never stores
it.

Each of these lines counts only when its words start the message, right
after the engine's prefix, which the line must have in full: the time and
frame in square brackets, exactly one log category, and at most one
verbosity word (`Fatal`, `Error`, `Warning`, `Display`, `Log`, `Verbose`,
`VeryVerbose`), as in `[2026.01.02-03.04.05:678][  0]LogExample: Display: `.
A chat line, which has the player's name or a tag between the category and
the text, never counts; neither do the same words anywhere else in a line.
The flush line counts only with its `[SHUTDOWN]` or `[EXIT]` tag. The
server id of a run is the first one its log names. A server repeats text that users chose (its command
line with the server name, rule values and extra arguments; names; chat),
but none of it can hold a line break, so none of it can stand at the start
of a line. ESM reads the log in whole lines, as the server wrote them and
before anything is masked or cut; the rest of an unfinished or over-long
line is dropped, never taken for a line of its own. The patterns live in
`internal/gameserver`, and nowhere else.

**Stop.** On Linux a stop is exactly **one SIGINT**: the server saves its
world and exits (exit code 130) within seconds. ESM then waits up to
`stop_timeout` (default 120 s). It never sends a second signal and never
kills the server: a second signal while the server shuts down may end it
before its save is written, and a kill certainly does. A server still
running when the wait ends is left running; the instance becomes `failed`
with a reason that says so, and the stop answers 422 `stop_timeout`. A
later stop of the same server waits again without sending anything (ESM
records the signal it sent, in `run/pid.json` or `run/stop-signal.json`, so
this holds across ESM restarts). Ending such a server by force is left to
the box owner, who knows it may lose the last minutes of the world. Restart,
update, restore, a ready timeout and the crash back-off all stop the same
way. On Windows (process mode, for development) ESM writes a stop request
file and kills the server after `stop_timeout`.

**Crash.** A server that goes away without a stop request has crashed. With
`restart_on_crash`, ESM restarts it after `base * 2^(n-1)` (capped at
`max`), where n counts crashes inside `window`. At `max_crashes` crashes
inside the window ESM gives up: the instance is `failed` with `gave_up`, and
nothing restarts it until someone starts it by hand (which clears the
count).

**Supervisors.**

- *systemd* (Linux, preferred): each server is a transient user unit
  `esm-<name>` started with `systemd-run --user`, which applies memory and
  CPU limits. ESM only touches units named for instances in its root and
  marked with its root in the description. Every unit has
  `KillSignal=SIGINT`, `KillMode=mixed`, `SendSIGKILL=no` and
  `TimeoutStopSec=infinity`, and ESM stops a unit with `systemctl --user
  stop --no-block` (the main process gets the one SIGINT) and then waits
  `stop_timeout` itself. The unit is then deactivating, so a `systemctl
  --user stop` from outside ESM, before or after ESM's own, sends nothing
  more; with a stop timeout on the unit, systemd would send the kill signal
  again when it ran out, even with `SendSIGKILL=no`. (So an outside
  `systemctl --user stop` waits for as long as the server takes.) A stop by
  ESM while the unit is already being stopped sends nothing. The
  check, the record and the signal of a stop happen under one lock per
  instance, so stops at the same time send one signal between them.
  The box owner turns on lingering once (`loginctl enable-linger
  <account>`) so units survive logouts.
- *process* (Linux and Windows): a detached child process. ESM records its
  pid, start time and executable, and checks all three before it signals or
  kills anything, so it never touches a process that reused the pid. Limits
  are not enforced in this mode.
- *auto* picks systemd when `systemctl --user` works, otherwise process.

**ESM restarts.** Stopping the service leaves game servers running. When it
starts again it finds them (pid records or units) and watches them again.
A live server ESM started earlier is `running` at once, with ready source
`adopted`. ESM looks for its ready signals again only to show which one
confirms; if none does within `ready_timeout`, the reason says so and the
server keeps running. An adopted server is never stopped for that. Then ESM
starts every `autostart` instance that is not running.

On a box shared with other services, ESM runs as its own non-root account.

## Builds

A build folder has a `manifest.json`:

```json
{
  "version": "1.2.0",
  "commit": "abc1234",
  "channel": "live",
  "default_map": "/Levels/Example/Example",
  "executables": { "linux": "Game/Binaries/Linux/GameServer", "windows": "Game/Binaries/Win64/GameServer.exe" },
  "files": { "Game/Binaries/Linux/GameServer": "<sha256>", "...": "..." }
}
```

Every file except the manifest must be listed with its SHA-256, and the
server binary for the box's operating system must be listed.
`executables` names the server binary for each system, wherever the game
keeps it inside the build; ESM writes no game path of its own. The server
runs with the build's top folder as its working folder. `default_map`
(optional) is the map an instance loads when it names none. A build is
installed from:

- a folder inside the import folder (copied; links and special files
  refused);
- a `.zip`, `.tar.gz` or `.tgz` archive inside the import folder (unpacked
  with path checks: no absolute paths, no `..`, no links, no devices, no
  duplicate names, size and file-count limits);
- an `https` URL to such an archive, with a required SHA-256 (plain http is
  refused; redirects must stay on https). A failed download names only the
  class of the server's status; the details go to the service log.

The import folder is `<root>/imports` unless `build_import_dir` says
otherwise. A relative source is taken from it. ESM opens local sources
through an `os.Root` on that folder, so neither `..` nor a link leads out of
it, and any other path is refused with `source_not_allowed`, an answer that
says nothing about the path (whether it exists, what it is, who may read
it).

**A build runs with ESM's own rights.** A build is a program, and its
server runs as the ESM account: it can read every file in the root, the
secrets files with users, token hashes and every instance's passwords
included, and connect to the unix socket, which acts as admin. Installing
a build is therefore as much as being admin, and only the `admin` role may
do it (`POST /api/v1/builds`). The `operator` role can still update an
instance to a build an admin installed, and the `site` role can also run
a Steam source of `esm.json` (`"source": "steam:<name>"`), which is a
program the admin chose to trust, never a folder, an archive or an address
(see [The site role](#the-site-role)). Keeping game servers away from
ESM's files is an open item (see [Open items](#open-items)).

Everything is unpacked into `tmp/`, the manifest and every hash are checked,
and only then is the folder moved into `builds/<version>/`. Files are made
read-only. An existing version is never replaced. One build is shared by
every instance that runs it; nothing an instance writes goes into it.

**`steam_appid.txt`.** A real server writes this file next to its binary
when it starts (the Steam app id, in builds that are not Shipping builds).
That would be a write into a shared, read-only build. So when `steam_app_id`
is set, ESM writes the file there itself at install, after the hashes are
checked and before the build is moved into place, read-only like the rest
(a build that brings the file keeps its own). Builds installed while it was
unset get none; `esm doctor` names them. Whether the server accepts a file
that is already there and read-only, instead of writing its own, is
UNCONFIRMED.

**Update** switches an instance to another build of its channel: back up
the saves, stop the server if it runs, switch the build, start, and wait for
ready. If the new build does not become ready, ESM stops it, switches back
and starts the old build again; the answer says the update failed and was
rolled back. A rollback puts the previous build back, not the saves: what
the new build already wrote to them stays. To go back to the saves from
before the update, restore the backup the update made (see
[Backups](#backups)).

**Pruning** removes every build that no instance uses as its current build,
as one of its newest `keep_previous_builds` previous builds, or as the
build an unproven automatic update goes back to (`update_rollback_build`,
see [Automatic updates](#automatic-updates)). While an update of an
instance runs, the build it started from and the build it goes to count as
used by that instance too, until the update has ended either way. A single
build can be deleted when no instance uses it. Builds of a Steam source
are also pruned after each install from that source (see
[Builds from Steam](#builds-from-steam)).

**Making a manifest.** `esm build manifest <folder> --version V
--executable linux=<path> ...` writes the manifest of a build folder: the
SHA-256 of every file, under the rules of an install (no links or special
files, clean names that differ in more than case, the file-count limit),
checked for every system it names a binary for.

### Builds from Steam

A Steam source (`steam_sources`) is a Steam app (a dedicated server tool
app) and, usually, a password-protected beta branch. `esm build install
steam:<name>` (`POST /api/v1/builds` with that source; admin) and the
source's own checks every `check_every` do the same:

1. One SteamCMD run at a time. ESM writes a script into a fresh folder
   `steam-cache/.run-<random>/` (0700, the file 0600):
   `force_install_dir`, `login anonymous`, `app_update <app> -beta <branch>
   -betapassword <password>` (plus `validate` when a person asked), `quit`,
   and runs `steamcmd +runscript <file>` with `HOME` set to
   `steam-cache/<name>/home`. The folder is removed after the run. The
   password is never on a command line, in the environment, in a log or
   in the audit log; SteamCMD's output is masked before ESM keeps any of
   it.
2. A wrong password (SteamCMD says "Invalid Password") is `wrong_password`;
   any other failure is `steamcmd_failed`, with the last error line.
3. ESM reads `steamapps/appmanifest_<app>.acf` with a strict, bounded
   parser (quoted KeyValues text only, at most 1 MiB, depth 16, strings of
   4 KiB): the app id must match, `StateFlags` must say "fully installed",
   and `buildid` gives the version `steam-<name>-<buildid>`.
4. When that build is installed already, nothing more happens. Otherwise
   ESM adds up the size of the app's files (without `steamapps/`) and
   reads the free space of the file system that holds `builds/`. With less
   than twice that size free, the install is refused (409
   `not_enough_space`, with both sizes; also in the service log and the
   source's state) and nothing is copied; the next check or install tries
   again. Where the free space cannot be read, the install goes ahead and
   the service log says so once. Then the app's files are copied into the
   install work folder (links and special files refused), a manifest is
   made for the copy (channel, default map and executables from the
   source), and the install finishes like any other: hashes checked,
   `steam_appid.txt` placed, read-only, moved into `builds/`.
5. After a new build is installed, the source's builds are ordered by
   build id (as numbers) and those beyond the newest `keep_steam_builds`
   (default 3) are removed when no instance uses them (see Pruning above).
   The build just installed is always kept, even when the branch went back
   to an older build id. Builds of other sources and builds not from Steam
   are never touched. A removal is in the service log and in the audit log
   (`build.prune`, by the system).

The cache keeps the app's files, so a check when nothing changed is quick
and a new build is a delta download. A box holds each build twice (the
cache and `builds/`). The source's state (`GET /api/v1/steam`, `esm steam
list`) says what it last saw and whether the last run failed; an automatic
check that fails is written to the audit log when its error changes.

### Automatic updates

An instance follows the Steam source its current build came from (a build
`steam-<source>-<buildid>`); an instance on any other build follows none.
Its update target is the source's last seen build, when that is installed,
of the instance's channel and not its own build (so a build id set live
again on Steam is followed too). `auto_update`:

- `off` (default) and `install`: the target shows as available
  (`update_available`, `update` in the instance, the dashboard and the
  overview); nothing else happens. The source's checks install builds
  whatever the instances are set to.
- `restart`: the scheduler (every 15 seconds) updates a running instance
  with the usual update (backup, one stop signal, start, wait for ready,
  roll back) as soon as its server answers the query port (A2S_INFO) with
  0 players. While players are on, the count is not known, or the instance
  is starting, stopping, crashed or failed, it waits and says why. After
  `update_max_wait` (default 6h) it raises one warning (an `update` event
  and an audit entry) and keeps waiting. The update asks the player count
  again before its backup, and once more right before the stop (after the
  backup); a player who joined meanwhile puts it off, like an update
  refused because the instance is busy, and the scheduler tries again
  later. A backup made by an update that is then put off is removed again,
  and an automatic update prunes older backups (to the instance's `keep`)
  only once it goes ahead, so updates put off again and again on a busy
  server never push older backups out. An automatic update that failed is
  not tried again for the same build; a newer build, or an update by hand,
  starts over.
- `restart`, stopped instance: an automatic update never starts a server
  that is not running (an operator may have stopped it on purpose). It
  backs up the saves and switches the build (the old one goes to the
  previous builds), and starts nothing. The instance is marked
  `update_unverified` (with `update_rollback_build`, the build it ran
  before; over several such updates that stays the build that last ran),
  kept in `instances/<name>/run/autoupdate.json`. The next start, by API,
  command line, page, a restart or autostart, starts the new build and
  waits for ready like an update does, whatever `wait` says. If it does
  not get ready, ESM stops it, switches back to the old build and starts
  that, with the same events and audit entries as a failed automatic
  update, and records the failed build so automatic updates do not try it
  again; the start answers 422 `update_failed`. When it gets ready the
  mark goes. While the mark is set, the build to go back to counts as in
  use, so pruning keeps it. An update by hand of a stopped instance still
  starts the new build to prove it and stops it again, as before.

An update by hand to an older build of the same source (a lower build id)
pauses the instance's automatic updates until the source's newest build
has a build id above the one the instance left; any other update by hand
ends a pause. The failed build and the pause are kept in
`instances/<name>/run/autoupdate.json`, so they hold across restarts of
ESM. When there is nothing to update to any more, the last failure is
forgotten.

Each step is an `update` event (`available`, `started`, `updated`,
`failed`, `postponed`, `overdue`, `paused`); each automatic update, each
put-off one and each overdue warning is in the audit log as actor kind
`system`.

## Trust

**Releases.** A release is trusted because of its signature, not because
of where it comes from. The release workflow signs `SHA256SUMS` with an
Ed25519 key whose public half is built into ESM; the private half is the
secret `ESM_RELEASE_KEY` of the GitHub environment `release` (deployments
from `v*` tags only) and a copy the project owner keeps offline. The
workflow builds, tests and runs govulncheck (a known vulnerability stops
the release) in a job without secrets and with a read-only token, signs in
a job that runs only the `esm-sign` binary the build job made, and
publishes in a third job with the write token and no key.
`SHA256SUMS` starts with `version <tag>`, so the signature covers which
release the binaries belong to. ESM fetches the release list, the binaries and the two files over
https from GitHub (redirects on https only, time limits, size caps: 1 MiB
for the release list, 64 KiB for `SHA256SUMS`, 256 MiB for a binary), and
takes a binary only when the signature verifies, the signed version is
the release's tag and newer than the running ESM (unless forced), and the
binary's SHA-256 is the one the signed list names. A release whose files
lack the signature is refused. So GitHub, a proxy or a mirror cannot change
a release's files or pass an older signed release off as a newer one; it
can still withhold releases, or keep offering an old one (which a box does
not take, as it is not newer). The release check that only shows whether
a newer release is out reads the unsigned tag; a self-update checks the
signed version. Whoever holds the private key can make releases every ESM
accepts; a new key needs a release, signed with the old one, that carries
the new public key. `esm-sign` checks the key against the built-in public
key before signing, so a wrong secret fails in the workflow and not on the
boxes. Updates never happen on their own: a person runs `esm update-self`
or the admin-only `POST /api/v1/box/self-update`.

`esm update-self` replaces the binary and ends nothing; the running
service goes on with the old binary until it is restarted. The API call
ends the service a moment after it answers, so that its service manager
starts the new binary, and does that only when something will: on Linux
when systemd runs ESM as a service (systemd sets `INVOCATION_ID`; the unit
of `esm service install` has `Restart=always`). Otherwise, and always on
Windows, where ESM has no service manager, the call is refused with 409
`no_service_manager` and nothing changes, unless the caller sets
`exit_anyway`; ESM then updates, ends, and has to be started by hand (the
page asks before it sends that). After a call that ends the service for a
restart, the page looks at `GET /api/v1/box` every 2 seconds and loads
`/box` again (no notice, no health check) once ESM answers with the new
version, or answers without the login (sessions are kept in memory, so a
restarted ESM has none); it gives up after 60 seconds and says that ESM
did not come back. An update holds the lock file `<binary>.update.lock`
next to the binary while it runs (made with `O_EXCL`), so updates from the
command line and the service never replace the binary at the same time: a
second one gets 409 `busy`, or the same error on the command line. A lock
older than 15 minutes was left by an update that did not finish (its
downloads end within 11 minutes) and is taken over. Once an update through
the API has put a new binary in place, that service takes no other until
it has ended.

**A new ESM that does not come up is rolled back.** After a self-update
the old ESM would be gone for good if the new one crashed at once, and
the box is managed from afar. So on Linux an update that puts a new binary
in place is not final until that binary has stayed up, and a failed one
is undone with no one logging in. It works through files next to the
binary (`release.MarkPending` and friends) and a shell script that the
service unit runs, because the new binary may not run at all:

1. The update writes `<binary>.update.pending` (JSON `from`, `to`, `time`;
   a file of its own moved over the name) after it has kept the old binary
   as `<binary>.previous` and before the new binary goes in place, so a
   pending file always has a `.previous` to go with it. Once the new binary
   is in place (and not before: an update that fails first keeps the last
   record), `release.Placed` removes the `.update.starts` and
   `.update.rolledback` of earlier updates. It is written by the update
   itself, so `esm update-self` and the API both do it; not on Windows,
   which has no unit.
2. The unit of `esm service install` has `ExecStartPre=-/bin/sh
   <binary>.update.sh <binary>` (and `StartLimitIntervalSec=0`, with
   `Restart=always` and `RestartSec=5`, so that systemd keeps starting a
   binary that keeps failing). The script, `internal/svcunit/rollback.sh`
   (plain POSIX sh, written next to the binary by `esm service install`,
   and not text inside the unit, whose quoting rules would make a script
   of several lines fragile), does nothing at all when the pending file is
   missing. If `.previous` is the binary that is there already (the same
   file, tested with `-ef`, or a copy with the same bytes, tested with
   `cmp -s`), the update never got its new binary in place; the mark is
   stale, there is nothing to put back (a file cannot replace itself, and
   GNU `mv` fails on it) and it must not outlive a binary put there by hand,
   so the script removes the pending and start files at once, at any start,
   and changes no binary. Otherwise it appends a line to
   `<binary>.update.starts` and
   counts the lines. At the 3rd (`release.RollbackStarts`) it links the new
   binary to `<binary>.failed` (a copy if links fail), moves `.previous`
   over `<binary>` in one step, writes `<binary>.update.rolledback` (the
   pending record with `rolled_back_at`), and removes the pending and
   start files. Without a `.previous` it says so, changes nothing and
   removes the pending and start files so that it does not repeat. It
   exits 0 whatever happens, and the `-` makes systemd ignore a failure
   or a missing script, so it can never keep ESM from starting.
3. A new ESM confirms the update once it has been up for
   `release.ConfirmAfter` (30 seconds, after its listeners are bound and
   serving): it removes the pending and start files. It does so only when
   it is not the old side of the update: not an ESM that put the new binary
   in place itself (it is on its way out), and not one that is the
   `from` of the pending file while another version is its `to` (an ESM that
   was started a moment before `esm update-self` ran; its timer must not
   confirm an update that has not run yet). The same ESM, whatever it is,
   also removes a stale mark: when `.previous` is the binary at the path
   (`release.SameAsPrevious`: the same file, or the same bytes) the update
   never got its new binary in place, as in step 2.
   Every ESM start also rewrites `<binary>.update.sh` when it is there and
   differs from the script built into the ESM
   (`svcunit.RefreshScript`, atomically, never making one that is not
   there), so a self-update, which replaces the binary only, also updates
   the script that goes with it.
4. The ESM that starts after a rollback finds `.update.rolledback`, writes
   one audit entry (`box.self_update_rollback`, actor `system`/`esm`, target
   `esm <failed version> to <restored version>`, `ok` true) and one warning
   to the log, remembers in `<root>/self-update.json` which rollback it
   reported (so a restart does not report it again), and shows it as
   `last_self_update` in `GET /api/v1/box`, in `esm status` and as a
   notice on the Box screen. The record stays until the next self-update
   puts a new binary in place (step 1 removes it); it needs no
   acknowledging.

What this does not do: the pending file is written by the ESM that runs
the update, so the update to the first release that has all this is not
protected (the ESM it starts from writes none), and the next one is. An
ESM put back that is older than [official
instances](#official-instances-and-steam-game-server-accounts) deletes an
official instance without deleting its Steam game server account, and
says nothing of it: the account stays in Steam until it is deleted by
hand. A new
ESM that stays up 30 seconds and then fails is not rolled back, and
restarting the service three times within 30 seconds of an update counts
like three failed starts. Files the new ESM changed (`esm.json`, with a
new setting the old ESM refuses) stay as they are. An old unit without the
script is not changed by a self-update: the owner runs `esm service
install --force`, then `systemctl --user daemon-reload` and `systemctl
--user restart esm`. A failed update on a box that does not run as the unit
is rolled back by hand.

**The release check.** With `update_check` on, the service looks up the
newest release (the release list alone, never a binary) at most every
`update_check_every` (default 5 minutes, at least 2 minutes), and only
while the box is in use. Every screen of the page and every
`GET /api/v1/box` reads the last result; one that finds it
`update_check_every` old or older starts a new look in the background and
still answers with the last result and its time, and the answers after
that look ended carry the new one. Between those reads a watcher waits
until the result turns `update_check_every` old and then looks again if a
read came since the last look started; if none came, it ends, and nothing
is looked up until the box is read again. So after the last read at most
one more look is made, and a read that comes within an interval of the
one before gets a result never older than the interval plus one look
(how late the watcher wakes up adds to that, but never ends it while the
box is read); after a longer pause the first read shows the old result,
with when it was made, and starts a new look. A look gets 15 seconds; one
that gets no answer ends, and its result says what failed.
`POST /api/v1/box/release-check` (the Box screen's "Check now", any role,
as it changes nothing) looks at once and waits for the answer. One look
runs at a time: a check by hand while a look runs waits for that one; one
within 60 seconds of the end of the last look gets its result again
(`reused`) without asking GitHub, so a burst of clicks asks once. With
`update_check` off nothing is looked up, by hand neither, and the page
has no "Check now". `esm version --check` asks GitHub itself, each time.

GitHub answers a limited number of lookups an hour from one address
without a login (60), and `esm update-self` and the API's self-update use
the same lookup, so the check spends few of them. Every look sends the
ETag of the last answer in `If-None-Match`; GitHub answers 304 Not
Modified while the release list is unchanged, and the check keeps the
release it knew, with the new time. A look that GitHub refuses with 403 or
429 (asked too often) makes the check wait until the time the answer
names: `Retry-After` (seconds or a date), or `X-RateLimit-Reset` when
`X-RateLimit-Remaining` is 0 or missing, the later of the two, held
between 1 minute and 1 hour; 15 minutes when it names none. Until then
nothing is looked up, by the reads, the watcher or a check by hand, which
answers the last result with `reused` and `retry_after`. The status keeps
the release known before, says until when it waits and when that release
was looked up, and carries `retry_after`.

**Steam.** A Steam build is trusted as far as Steam and the accounts that
upload builds to the app are: ESM does not check a signature of its own on
it. SteamCMD (Valve's program) runs with ESM's rights. The manifest of a
Steam build is made by ESM from what SteamCMD left in the cache, so its
hashes prove only that the installed build is what the cache held. An
install a person asks for runs SteamCMD with `validate`, which checks the
cache against Steam; the automatic checks skip that, to stay cheap. The
branch password keeps a test branch to the people who know it; ESM keeps
it like the other secrets.

**ESM as a service.** `esm service install` writes a systemd user unit
(`~/.config/systemd/user/esm.service`, `Restart=always`) and the rollback
script the unit runs before every start (`<binary>.update.sh`; see
[Trust](#trust)), and runs nothing: not `systemctl`, not `loginctl`.
It uses `KillMode=process`, so stopping ESM stops ESM alone: game servers
of the process supervisor are ESM's children, and systemd would otherwise
end them too.

## Ports and the firewall

ESM never changes firewall rules. It shows the ports of every instance
(create, list, status, the API) and the configured ranges (doctor, box
status), and `GET /api/v1/box/firewall` (the Box screen's "Show firewall
commands") gives the ufw and firewalld commands that open the **query**
port range for UDP. Only the query ports need to be reachable from outside:
a server opens no socket on its game port, and players join through Steam's
relay over outbound UDP. A server is never given a bind address, so its
query socket listens on every address of the box; the firewall decides
where it is reachable. Opening the query ports, and only them, is up to the
box owner.

To find out whether a port is free, ESM binds it for UDP and TCP for a
moment on the instance's `bind_ip`, or on all interfaces when that is
empty. In a test binary ESM binds loopback addresses only (its API listener
too) and refuses anything else without binding it: tests never make a
desktop firewall ask about them.

## Watching

The service keeps an in-memory event bus. Every event has an increasing id,
a time, a type (`state`, `log`, `build`, `update`, `job`, `audit`), an
optional instance and JSON data. `GET /api/v1/events` streams them as Server-Sent Events; a client
that reconnects with `Last-Event-ID` receives what it missed while the
events are still in memory. New server log and console lines are published
as `log` events, which is how `esm logs -f` follows a server.

An event can be restricted when it is published: the `read` role then gets
a public form of it, or does not get it at all, both live and when it asks
for remembered events. That is how the output of an instance with passwords
on the command line is kept from that role (see [Passwords](#passwords)).

Publishing never waits for a subscriber. Each subscriber has a buffer
(1024 events for a stream); a subscriber whose buffer is full is dropped,
and the others go on getting every event. A stream also gives each write
to its client a deadline (a minute). So a client that stops reading, or
reads too slowly, can hold up neither a state change nor another client:
its stream ends, and it reconnects with `Last-Event-ID`.

A stream lasts only as long as the login it was opened with. Before every
event and every keep-alive it checks that its token still exists, or that
its session is still open (not logged out, not expired), with the same
role; if not, the stream ends without sending the event, and a reconnect
needs a valid login.

## Backups

A backup copies the server's whole save folder (every file below
`data/Saved/SaveGames/`: the world saves, their metadata and the game's own
older copies) into
`backups/<name>/<UTC time>-<reason>/` with a `meta.json` (time, reason,
build, files, size). If the server runs, ESM first waits up to
`backup_save_wait` for its next world-saved log line (the fixed marker at
the start of a line, see [Life cycle](#life-cycle)), so the copy is a
complete save; if none comes, it copies anyway and marks the backup
`save_confirmed: false`.

Backups are made on demand, on a schedule (`backup.every`), before every
update (`pre-update`) and before every restore (`pre-restore`). After each
backup the oldest ones beyond `backup.keep` are removed; the backup being
restored is always kept.

**Restore** stops a running server, backs up the current saves, puts the
backup's save files in place (files below the save folder that the backup
does not have are removed), and starts the server again if it was running.
A restore refuses a backup that names any file outside the save folder.

Scheduled restarts (`schedule.restart_at`) restart running instances at
the given local times; a time that passes while an instance is stopped is
skipped.

## Weave Data

Weave Data is what the game calls the trade between the servers of one
cluster: players upload items, tames and their characters on one server
and download them on another, and the servers may share one tribe list
(EchoesOfDurinn#375, the game's `docs/design/CLUSTER-TRANSFER.md`). The
game runs it only when it is told so and the server has a cluster id; a
cluster id alone only groups servers. Official servers already carry a
cluster id, so ESM never turns Weave Data on by itself, and an instance
that has it off is passed none of its switches (never one that says
`False`): its command line is the one it had before.

- **`weave_data`** (default off) needs a `cluster`: turning it on without
  one, or clearing the cluster while it is on, is refused with 422
  `invalid`. On, the server is given `-ClusterEnabled=True` and
  `-ClusterDir=<root>/clusters`. That one folder is shared by every
  instance of the box (the game keeps `<cluster>/` in it, and every
  server of a cluster needs the same one, its signing key `cluster.key`
  among it); it is ESM's, outside every instance's folder and every
  build, so neither an update nor a delete reaches it. ESM makes it and
  `clusters/<cluster>` (0700) before each such start. Clusters on two
  boxes do not share a folder: Weave Data runs between the servers of one
  box.
- **`share_tribes`** (default off) adds `-ClusterShareTribes=True`, only
  with `weave_data` on. The game's rule: "Shared tribes: when this server
  first starts with shared tribes on, if any of its tribes clashes with
  the cluster's (a player already in a different cluster tribe, or a
  tribe name already taken), ALL tribes on this server are wiped.
  Buildings and tames go to each tribe's owner. The first server of a
  cluster never clashes." So a change that puts shared tribes in force
  (`weave_data` and `share_tribes` on with a cluster, where they were not
  all, or a move to another cluster while they are) is refused with 409
  `share_tribes_unconfirmed`, whose message is that warning, unless it
  carries `confirm_share_tribes: true`; a create that sets all three needs
  it too. Setting `share_tribes` while `weave_data` is off needs nothing:
  the change that then turns `weave_data` on does. The page asks with the
  warning and sends the change again on a yes; the command line takes
  `--confirm-share-tribes`.
- **Who may.** Both are an admin's. The site role may send neither, nor
  `confirm_share_tribes` (403): whether a server trades with its cluster
  and whether its tribes may be wiped are choices made on the box.
- **The switches are ESM's own.** `-ClusterEnabled`, `-ClusterDir`,
  `-ClusterDirOverride` (ARK's name for the folder, which the game also
  reads) and `-ClusterShareTribes` are reserved: no rule and no extra
  argument may name them, so nothing turns Weave Data on, points a server
  at another folder or shares tribes behind those two settings. The
  tuning of Weave Data (upload expiry, limits, what may be uploaded or
  downloaded, the hold, the servers uploads are accepted from) is rules,
  `-Cluster<Key>=`, in the catalog's `cluster` group (see
  [Game settings](#game-settings)); they matter only with Weave Data on.
- **Kept beside the settings.** `weave_data` and `share_tribes` are in
  `instances/<name>/weave-data.json`, not in `instance.json`: an earlier
  release reads `instance.json` with every unknown field refused and could
  not start the instance if they were there. That release never opens the
  file, so after going back it starts the server without Weave Data, the
  safe way round. A file that cannot be read leaves both off (logged). An
  instance with `weave_data` on and no cluster (an earlier release cleared
  it) carries the warning `weave_data_without_cluster`, and its server is
  given no Weave Data switch.
- **The cluster list** (`GET /api/v1/clusters`) names, for each cluster,
  the instances with Weave Data on and those with shared tribes too: the
  game needs shared tribes the same on every server of a cluster.

### Cluster snapshots

The folder of a cluster holds what players uploaded and have not
downloaded yet, characters on their way between servers, the ledger of
every move and the cluster's signing key. It belongs to no instance, so no
instance backup holds it. ESM looks 5 minutes after it starts and then
every hour, and once a day copies the
folder of each cluster in use (an instance has Weave Data on in it, and a
server made its folder) into `backups/_clusters/<cluster>/<UTC time>-daily/`:
`cluster.tar.gz` (every file and folder below it, inside one folder named
after the cluster) and `meta.json` (time, files, sizes). It is written in
a `.tmp-` folder and renamed into place once whole, so a listed snapshot
is complete; a failed one is tried again at the next look, and what an
unfinished one left is cleared. The copy is taken while the servers run,
file by file, so it is not one moment of the folder: the game writes each
file whole under a new name and renames it, so a file is the one before
or the one after; one that shrinks while it is copied is padded and named
in the snapshot's `changed` list. Links, anything that is neither a file
nor a folder, folders more than 16 deep and files that cannot be read are
left out and named in `skipped`. A link is never followed: a folder is
opened only as the plain folder that was looked at, and a file only when
the file opened is the one looked at.

Snapshots are kept `cluster_snapshot_days` (14 by default); the newest
of each cluster always stays whatever its age, so a cluster no longer in
use keeps its last one. They are listed by `GET /api/v1/cluster-snapshots`
(`?cluster=` for one; any reader), `esm cluster-snapshots`, and on the
Clusters screen (the newest of each).

A snapshot is **never** put back by ESM, and there is no call, command or
button that puts a whole one back: the folder holds entries that were
downloaded since, and putting it back would hand them out again (a dupe).
Nor can a snapshot be downloaded through ESM, because it holds
`cluster.key`, which must stay on the box. An admin who needs one entry
back takes it out of the archive on the box by hand, as the game's admin
guide says, and gives it back in the game with
`Durinn.Cluster restore <entry>`, which checks the cluster's ledger first.

## Log retention

The logs of a game server hold what its players did and said: the server
log and the console output can name players and their Steam ids, and the
game's chat log has every message with its sender. ESM keeps them no
longer than `log_retention_days` (default 90): when the service starts,
and then every hour, it deletes every regular file in an instance's log
locations whose last change (modification time) is older than that.

The log locations of an instance, below `instances/<name>/`:

| Location | What is there |
|----------|---------------|
| `logs/` | the server log (`-abslog`) and the one of the start before, the engine's own backups of either, and those set aside (`.unsafe`, see [On the command line](#on-the-command-line-compatibility-mode)) |
| `data/Saved/Logs/` | the engine's log folder (`-UserDir` puts it there); the game writes its chat log in it, `Chat/chat-<UTC date>.log`, one file a day (game source: `DurinnChatConfig.cpp`, `docs/design/CHAT.md` section 9) |
| `data/Saved/Crashes/` | crash reports, each with a copy of the server log. A dedicated server runs unattended and the game does not agree to crash uploads, so the engine writes none today; the folder is covered in case a build does |
| `data/Saved/Reports/` | problem reports the game filed (`<UTC time>/report.json` with the player's id and Steam id, `log_tail.txt` with the last 300 lines of the log), kept after they are sent (game source: `DurinnProblemReportSubsystem.cpp`, `docs/design/PROBLEM-REPORTS.md`). The commands that file one run on a player's machine, so a server writes none today; covered in case one does. A bundle whose `report.json` is deleted before it was sent is marked failed by the game and not sent |
| `console.log`, `console.previous.log` | the server's standard output and error (on Linux every log line, a copy of the server log), and the same names with `.unsafe`; by name, nothing else in the instance folder |

Every location is searched to any depth (at most 16 folders down), so the
chat log's own folder is covered. Nothing else is touched: not the saves
(`data/Saved/SaveGames/`), the backups, the builds, the settings, the
secrets, the run folder or the rest of the data folder, and not ESM's own
files (`audit.log`, the SteamCMD output in `steam-cache/`). ESM's own
service log goes to standard error, so to the journal under systemd; the
journal's own retention applies to it. Folders are never removed.

A sweep never follows a link: a log location that is a link, or that has a
link (or anything but a folder) on the way to it, is skipped and named in
the service log; a link inside a location is left alone; an instance
folder that is a link is not swept (and when the `instances` folder itself
is not a plain folder, none is, with a warning).

That holds while the folders change under a sweep too. A location is
reached from ESM's root one folder at a time: each folder is looked at
(`lstat`) in the folder before it, opened from a handle on that folder,
and compared with what was looked at; no path of more than one folder is
resolved. So every folder a sweep opens is the real folder it looked at
in the folder it held, whenever a link is put there: one there when its
folder is looked at is skipped; one put there between the look and the
opening is refused, unless it leads back to the very folder that was
looked at (moved aside), which is then the folder opened (`os.Root`
follows a link that stays inside the folder held and refuses one that
leaves it); and one put there later is not used, as the sweep goes on in
the folder it holds.
The folders below a location are opened the same way. A file is removed
through a handle on its own folder after a last look right before the
removal, and left for the next sweep if it is no longer the same regular
file with the same size and last change. On Linux the removal (`unlinkat`
without `AT_REMOVEDIR`) cannot remove a folder at all.

What is left, all of it the doing of a process of the ESM account (the
account the game servers run as, which could delete those files itself):
a real folder moved to a log location is swept like the one that was
there, and a folder moved away after the sweep passed it is still swept
under its new name; an old log file replaced by another file or a link in
the moment between the last look and the removal has that removed instead
(a link itself, never what it points to), never a folder and never an
entry of another folder. Outside Linux (development systems) an empty
folder put there in that moment would be removed too.

The console output is new at every start, like the server log: the start
renames `console.log` to `console.previous.log` (replacing the one before),
so each file holds one start and ages out as a whole. An empty
`console.log` is left where it is instead, for the next server to append
to: the supervisor makes the file before it starts the server, so a start
that failed leaves an empty one, and renaming that would replace the
output of the last run that wrote any. The console tail and download show
the current start only.

**How long a line is kept.** A file is judged by its last change, and it
keeps that when a start renames it to `*.previous.log`. So a line is
deleted at most the retention after the last write to its file, plus up
to an hour (the sweep): a chat line within the retention plus one day (a
file holds one UTC day), a line of the server log or the console output
within the retention plus the time that run lasted. A server that runs
for weeks without a restart keeps its first lines for the retention plus
those weeks. A file that is being written is left alone only as long as
the server wrote to it within the retention: the live log of a server that
has been silent for longer is deleted like any other, and on Linux the
server then writes to a file that no longer has a name (the live tail and
download lose it until the next start).

**Recommended for official servers** (where a promise like "logs are kept
no longer than 90 days" has to hold): restart them on a schedule
(`schedule.restart_at`), and set `log_retention_days` to the promised days
minus the longest time between two restarts in days, minus one for the
sweep and slack: with a daily restart, `"log_retention_days": 88` keeps
every line under 90 days. A restart time that passes while the instance is
stopped is skipped, which is harmless: a stopped server writes nothing. A
restart that does not happen (a server that does not stop within
`stop_timeout` is left running) makes that run, and so the time its lines
are kept, longer; the instance's state says so.

An instance that a life-cycle operation holds (a start, a stop, an update,
a backup) is left for the next sweep. Folders of instances ESM did not load
(an unreadable `instance.json`) are swept too.

Each sweep that deleted something says so in the service log (`old logs
deleted`, per instance: files and bytes) and writes an audit entry by the
system: action `instance.logs.prune`, actor `system`/`log-retention`, the
target `<name>: <files> files, <bytes> bytes, older than <days> days`. A
file that could not be deleted (or a folder that could not be read) is
warned about and written to the audit log as a failed entry when it first
shows and whenever it changes, not at every sweep; the sweep tries it
again every hour. A summary line, `log retention sweep`, ends every sweep:
at `info` level for the sweep at the start and any that deleted something
or met a new problem, at `debug` otherwise. With `log_retention_days` set
to `0` nothing is deleted and the start says retention is off.

## Jobs

The calls that take long (an update, a backup, a restore, the install of a
build, ESM's own update) run synchronously inside their request, and still
do. With `?async=true` they are started as **jobs** instead, so that a panel
can show how far one is and a dropped connection cannot cancel the work.
The code is `internal/jobs`; `internal/api/jobs.go` is the API's side of it.

- **The call is checked first, then the job starts.** An async call is
  checked as the call that waits is, and every refusal that the request
  alone decides is answered at once with the same status and code: the
  role, the body, the instance, the build, the backup (`Manager.CheckUpdate`,
  `CheckBackup`, `CheckRestore`, `builds.Manager.CheckInstall` and
  `steam.Manager.Check` do the looking, with the same code the call itself
  then uses), the site role's limits, and for ESM's own update what needs no
  release server (`Options.SelfUpdateCheck`). What needs the file, the
  network or the instance's state at the moment it runs (a wrong sha256 of a
  local archive, a download, a build that exists already, `up_to_date`) ends
  the job as `failed` with the code the call would have answered; the job
  runs through the same functions, so the codes are the same. Then the job is
  started and the answer is 202 with the job and `Location:
  /api/v1/jobs/{id}`. At most 32 jobs run at once (429 `busy`), and none is
  started while ESM ends (503 `shutting_down`).
- **A context of its own.** The work of a job gets a context that comes from
  the runner, never from the request: the client may go away, and neither it
  nor a request that ended can stop the job. (An update, a backup and a
  restore already did their work with a context cut loose from the request;
  an install and ESM's own update used the request's, and a client that left
  ended them midway. A job that is not async is as it was.)
- **State and steps.** A job is `running`, and then `done` (with the
  `result` the call answers), `failed` (with the `error`, `code` and
  `message` as the call answers it) or `cancelled`. It records its steps
  with the times they began and ended; `step` is the step it is in, or of a
  finished job the one it ended in. The code that does the work tells its
  steps through the context (`jobs.Step`, `jobs.Progress`, `jobs.Commit`);
  they do nothing in a context without a job, so a call that waits runs
  the very same code. Steps: update `backup`, `stop`, `switch_build`,
  `start`, `wait_ready`, and `rollback` after a build that did not get ready
  (a server that was stopped is not stopped first, and is stopped again
  after the check); backup `wait_save`, `copy`, `prune`; restore `stop`,
  `backup_current`, `put_in_place`, `start`, `wait_ready`; install `download`
  (a URL or SteamCMD, with the bytes: for SteamCMD those of its
  `downloading, progress: 25.69 (123 / 480)` lines), `unpack` (an archive
  is unpacked or its sha256 checked, a folder is copied, the files of a Steam
  app are copied), `verify` (the manifest and the hash of each file) and
  `place`; self-update `verify_signature` (the newest release is looked up
  and its signed list of hashes fetched and checked, before the binary is
  downloaded), `download` (the binary, with its bytes), `place_binary` and
  `restart`. A part of the work that is one step of its own (the backup that
  an update or a restore makes) is run quietly (`jobs.Quiet`), so that its
  steps do not show inside the step of the job. Bytes are told at most four
  times a second.
- **Cancel.** `DELETE /api/v1/jobs/{id}` cancels an install, and nothing
  else: while the job is in `download`, `unpack` or `verify`, nothing has been
  put in place. Entering `place` is `jobs.Commit`, which the job takes under
  the lock the cancel takes too: of a cancel and the move to `place`, exactly
  one wins, so a build is never placed after a cancel was taken, and a cancel
  that is refused says so (409 `not_cancellable`: not an install, ended
  already, or placing). The install checks the job's context at each file it
  copies or checks and at each download read, so a cancel stops it within a
  file; SteamCMD is killed with its process group. The cancel needs the role
  that starts the job (the admin's for an install from a folder, an archive
  or an address; the site role's too for a Steam source), checked before
  the job is looked at for `not_cancellable`: an operator cancelling an
  update has the role to start one, and is told it cannot be cancelled; a
  reader is refused with 403. The call answers when the job has stopped, or
  after 5 seconds with the job as it is (`cancelling`). The job stays in the
  list, `cancelled`, with no result and no error.
- **Who and what is recorded.** The job names its `actor`, the audit entry
  of the call that started it: kind, id, role and, for a site token, the
  person it said it acts for. The actor and the target are cut and scrubbed
  as an audit entry's fields are (`audit.CleanActor`, `audit.Clean`), so
  what a site token wrote as the person it acts for never reaches a job, an
  event or an answer unscrubbed. The call is recorded when it is made, as
  accepted (like any call); the end of the job is recorded as `job.end`,
  with the same actor, `<id> <kind> <target>` as its target, whether the job
  was `done` and, if not, the error (or `cancelled`); a cancel is
  `job.cancel`. So a failed update is in the audit log as it is for the
  call that waits.
- **Events and the read role.** Every start, step, end and cancel of a job is
  a `job` event with the whole job (with its instance, for an update, a
  backup or a restore), and the progress of a download at most four times a
  second. Events are told in the order the changes were made. A job holds
  what the audit log records of the call, which is the operator role's and
  above, so every job event is restricted like a state event of a hidden
  instance (see [Passwords](#passwords)), also when it is asked for later:
  the `read` role gets the job as `readView` shows it, with no `id` and
  `acting_user` of the actor (its kind and role stay), the target of an
  install as its kind (`folder`, `archive`, the scheme and host of an
  address, a Steam source as it is), a self-update's result without the
  paths `binary` and `previous`, and, for an install or a self-update that
  failed, the `code` of the error with a text that names no path (`pathFreeErrors`
  has one per code, and a code it has not gets a text that only says that the
  operator role is shown why): the text of such an error is the one the call
  answers, and it may name the binary of ESM and its update lock, the import
  folder, SteamCMD, or the file an OS error names. The errors of an update, a
  backup and a restore keep their text (the read role is shown the same causes
  of an update in the instance's own `update.last_error`). The result and the error of a job on an
  instance with `secret_delivery: command_line` are redacted on top of that:
  a status with the notice for its reason and the notice for the text of the
  error; the steps and times are not secret. `GET /api/v1/jobs` and
  `GET /api/v1/jobs/{id}` redact the same way (the filter `?target=` is
  matched against the target as the caller sees it), also for an instance that
  is gone. The operator, admin and site roles get the job whole.
- **Memory only.** Jobs are in memory. The runner keeps the last 100 jobs
  and those that ended less than 24 hours ago (no more than 1000 that ended,
  whatever their age, so that memory is bounded); a job that runs is never
  dropped. They are lost when ESM ends or restarts, and a job that ran then
  is not resumed: the caller looks at the instance, the builds or
  `GET /api/v1/box` to see what became of the work. A self-update job is
  `done` when the new binary is in place and ESM is about to end, so the
  caller polls `GET /api/v1/box` for the new version.
- **Shutdown.** The service stops the HTTP servers (which wait for the
  requests that run), then waits for the jobs that run for as long as the
  same shutdown allows (30 seconds from `esm serve`), then asks what still
  runs to stop (its context ends: an install stops, a job that has nothing
  to stop it with, such as an update that waits for a server to be ready,
  ends when the manager closes, as the request would), gives it a few
  seconds, and goes on to close the Steam manager, the instances and the
  audit log. A job that was stopped by this ends `failed` with the code
  `shutting_down`. So jobs end the way the requests did.
- **Not jobs.** Start, stop and restart (`?wait=true` is their way to wait),
  deleting, and the calls that change a setting are quick or have their own
  wait and stay as they are. The command line's verbs stay synchronous too;
  `esm jobs` and `esm job <id>` only show jobs that others started.

## API overview

- JSON in and out, snake_case field names, no polymorphic fields, no
  integers above 2^53.
- Reads are GET. Every change is POST, PUT, PATCH or DELETE with a JSON body
  (an empty body counts as `{}`), at most 1 MiB. A body is exactly one JSON
  value: anything after it, a second value or a closing brace or bracket
  that nothing opened, is 400 `bad_request` and nothing is done.
- One error shape everywhere: `{"error": {"code": "...", "message": "..."}}`
  with 400, 401, 403, 404, 405, 408, 409, 412, 413, 415, 421, 422, 429 or 500. (The
  HTTP server itself answers malformed requests and request headers over
  the cap with a plain 400 or 431, without that shape or ESM's headers.)
- **Limits.** Request headers: at most 64 KiB, within 10 seconds. A request
  body: at most 1 MiB (413), within 30 seconds (408). A reply: the client
  has a minute to read it, counted from its first byte; in an event stream,
  a minute for each event. An idle connection is closed after 2 minutes.
  A log tail: at most 5000 lines (more is refused with 422), each cut to
  4096 bytes, and at most 4 MiB of lines in all (counted as JSON strings,
  the oldest left out first). The HTTP servers have no server-wide read or
  write timeout, because one would also end the calls that rightly take
  long (a start that waits for ready, a build download, an event stream);
  the API sets those deadlines per request instead.
- Every change writes an audit entry (who, what, target, success, error).
  Calls that try to change something are recorded whether they work, fail
  or are refused, and so is every call refused for lack of a role (403); a
  read refused for a missing login (401) or another host name (421) is
  not. Calls of a client without a valid login are recorded within the
  bounds of [Failed authentications](#logins-and-exposure), so that no
  client fills the disk without one. Audit entries and logs never contain
  passwords or tokens. Each text field of an entry is cut to 256 bytes, and
  reading the audit log skips a line it cannot read. The entry of a call
  by a token of the site role also names the person the token says it acts
  for, `actor.acting_user` (see [The site role](#the-site-role)).
- An instance carries a `revision` that grows with every stored change of
  it, and the calls that give or change one send it as a strong `ETag`;
  `PATCH /instances/{name}` and `PUT /instances/{name}/secrets` take
  `If-Match: "<revision>"` and answer 412 `changed`, doing nothing, when
  the instance is at another revision (see [Revision and
  If-Match](#revision-and-if-match)).
- An instance carries `warnings`, a list of codes: `secrets_on_command_line`,
  `secrets_unconfirmed` (both in [Passwords](#passwords)),
  `limits_not_enforced` (it has resource limits and the process supervisor
  does not apply them), `max_players_above_game_limit` (see
  [Instances](#instances)), `unsafe_stored_settings` and
  `command_line_too_long` (both in [Game settings](#game-settings)), and
  `weave_data_without_cluster` (see [Weave Data](#weave-data)).
- An instance carries `weave_data` and `share_tribes`, and
  `GET /api/v1/clusters` names the instances of each cluster that have
  them on; `GET /api/v1/cluster-snapshots` lists the daily snapshots of
  the clusters' Weave Data folders (see [Weave Data](#weave-data)).
- An instance also carries `live`, read when it is asked for and never
  stored: the server's memory (its systemd unit's cgroup under systemd,
  the resident memory of the process otherwise; not measured on Windows
  yet), the player count and last save from its status file, and the
  Steam server id the running server logged (`steam_server_id`, new at
  every start unless the server logged on with a Steam login token;
  whether it did is only in the server's own log). A value
  that cannot be known is null, and `unknown` says why. `scheduled` names
  the next timed restart and scheduled backup.
- `GET /api/v1/box` also reports the box's memory, CPUs, load average and
  the disk that holds the root, as the system reports them, with the same
  null-and-reason rule, the time zone that restart times use, and the
  [API listener](#the-api-listener) with its certificate's fingerprints
  (`api_listener`, null when it is off).
- `GET /api/v1/instances` gives every instance as `GET
  /api/v1/instances/{name}` does, with its state, build, ports, display
  name and `live.players`, so a panel needs one call for all servers.
  `live.players` is known only when the game server reports it, and null
  (with the reason in `live.unknown`) otherwise: a null is not 0.
- Downloads: `GET .../logs/download` gives a log as text with the rules of
  the log tail (at most the newest 16 MiB, read into memory, so at most two
  run at once and another gets 429 `busy`); `GET .../backups/{id}/download`
  gives a backup as a tar.gz (operator role). Both write in pieces, each
  with its own write deadline, so only a client that stops reading is cut
  off.

- Steam and updates: `GET /api/v1/steam` lists the Steam sources (never a
  password); `PUT /api/v1/steam/{name}/password` sets one (admin); `POST
  /api/v1/builds` with `{"source": "steam:<name>"}` runs a source (admin or
  [site](#the-site-role); 200 when its build is installed already).
  `GET /api/v1/box` carries `update_available`, `release` and
  `last_self_update` (the last self-update that did not come up and was
  rolled back, else null); `POST
  /api/v1/box/release-check` (read
  role, CSRF token from a browser session) looks for a newer release at
  once and answers with that `release` status (see
  [The release check](#trust)); `POST /api/v1/box/self-update` (admin)
  puts the newest release in place and ends the service for its service
  manager to start again (refused with 409 `no_service_manager` when
  nothing would, unless `exit_anyway` is set; see [Trust](#trust)).
- Official servers: `GET`, `PUT` and `DELETE /api/v1/steam-api-key` (admin)
  read whether the box's Steam Web API key is set, set it (checked with
  Steam) and clear it, never showing it; `POST /api/v1/instances` with
  `"official": true`, and `POST` and `DELETE
  /api/v1/instances/{name}/steam-token` (admin or
  [site](#the-site-role)), make, replace and delete an instance's Steam game
  server account and login token (see [Official
  instances](#official-instances-and-steam-game-server-accounts)).

- Jobs: `POST` with `?async=true` on `/instances/{name}/update`, `/backup`
  and `/restore`, `/builds` and `/box/self-update` starts a job and answers
  202 (see [Jobs](#jobs)); `GET /api/v1/jobs` (newest first, `?state=`,
  `?target=`), `GET /api/v1/jobs/{id}` and, for an install,
  `DELETE /api/v1/jobs/{id}` read and cancel them.

See [openapi.yaml](openapi.yaml) for every endpoint.

## Logins and exposure

- **Loopback by default.** The API listens on `127.0.0.1:8740`. ESM refuses
  to start on any other address unless `tls_cert` and `tls_key` are set. A
  reverse proxy with TLS in front of a loopback ESM is the expected way to
  reach the page from elsewhere; for the API alone there is the
  [API listener](#the-api-listener).
- **Host names.** On TCP, ESM answers only requests that name one of its
  own hosts in the `Host` header: `localhost`, `127.0.0.1` and `[::1]`
  with the listen port, the listen address itself when it is a specific
  address, and the names in `public_hosts`. Anything else, the page
  included, gets 421 `misdirected_request`. A page of another site that
  points its own name at 127.0.0.1 (DNS rebinding) sends its own name, so
  it reaches nothing. The unix socket is not checked.
- **Unix socket.** `<root>/esm.sock` (mode 0600) acts as admin; it is how
  the command line on the box works. It is made under a umask that leaves
  it to its owner, so it is never open to other accounts, not even before
  its mode is set, and ESM refuses to start when other accounts may write
  to its folder (they could remove or replace it). A socket path longer
  than the system takes (107 bytes on Linux, 103 on macOS) is refused at
  start with a message that says so; set `socket` to a shorter path. A
  stale socket file is removed at start; a socket that still answers means
  another ESM already serves the root.
- **Setup code.** While no admin exists, ESM makes a one-time setup code
  (24 characters, valid for 24 hours), prints it once and keeps only its
  hash. `POST /api/v1/setup` with the code creates the first admin.
- **Users and sessions.** Passwords need at least 12 characters and at
  most 1024 bytes (else 422 `invalid`, at setup, a change or a reset), and
  are stored as PBKDF2-SHA256 with 600,000 iterations. Login and setup take a
  JSON body only (`Content-Type: application/json`, else 415), which a form
  on another site cannot send, and refuse a request whose `Origin` header
  names another origin (403). The origin must match in scheme too: `http`
  on a plain listener, `https` when ESM has TLS or `behind_tls_proxy` is
  set; so an `https` page is another origin to a plain-http ESM on the same
  host, and a plain-http page is another origin behind a TLS proxy. A request without `Origin` is accepted, so
  the command line, curl and scripts work; browsers send `Origin` with
  every POST. A login sets the `esm_session` cookie: HttpOnly (scripts
  cannot read it), SameSite=Strict, Path=/, Max-Age 43200, and Secure when
  ESM has TLS or `behind_tls_proxy` is set. A session lasts 12 hours from
  login, however much it is used, and ends at logout, which clears the
  cookie (Max-Age=0); sessions live in memory, so a restart of ESM ends
  them all. The session id is only ever in the cookie, never in a reply
  body, a log or the audit log. Every non-GET call with the cookie must
  send `X-CSRF-Token` with the session's CSRF token, a random value of its
  own (given at login and by `GET /api/v1/session`), and an `Origin` header,
  when present, must match the scheme and the host. Failed logins are
  limited to 5 per 5 minutes per user name, and per client address for a
  client that connects from an address of its own (see the next point).
  Every failed login is answered after a pause of one second. The audit
  log keeps the name typed at login or setup only when it is an existing
  user's name; otherwise it says `(unknown)`, or `(invalid)` for text that
  cannot be a user name, so a password typed into the name field is never
  written down.
- **Changing a password.** A login changes its own password, and only
  with the current one: `POST /api/v1/session/password` from its browser
  session, with the CSRF token like every change (the form on the page's
  Box screen). The new password follows the rules above, checked first, so
  a refused one tests nothing and counts nothing. A wrong current password
  (403 `wrong_password`) is answered after the same pause as a failed
  login and counts against the same limit, with the same keys (the user
  name, and the address of a client with an address of its own): failures
  there make logins wait and failed logins make the change wait, so it is
  no faster a way to guess a password than the login. The change ends the
  login's other sessions and keeps the one it was made in. A token is not
  a login and cannot change any password, whatever its role (403
  `session_only`).
- **Setting a forgotten password.** `esm user passwd <name>` on the box
  sets a login's password without the current one. It works only over the
  unix socket, the command line's existing trust: only ESM's account can
  open it, and that account can read the users file anyway. The call it
  makes, `PUT /api/v1/users/{name}/password`, is answered on the socket
  only; over TCP it is refused (403 `socket_only`) for every caller, an
  admin's token or session included. It ends every session of the login
  and forgets the failed logins counted against its name. The command asks
  for the password twice with the terminal's echo off (by the system's own
  calls, without a module beyond the standard library), or, when standard
  input is not a terminal, reads one line from it; never from its
  arguments or the environment. The signals that would end it while it
  asks (Ctrl-C, SIGTERM, and on Linux Ctrl-\ and a hang-up) are caught
  before the echo goes off and turn it back on. Under mintty (Git Bash on
  Windows) standard input is a pipe, not a console, so nothing is asked and
  the typed line shows. No error of the command repeats text of its
  arguments or flags, and a name that is no login's is not repeated in the
  answer or the audit log either. Each change is an audit entry
  `user.password.change` (by the login) and each reset
  `user.password.reset` (by the socket), naming the login; none holds a
  password or a hash. `esm user list` (`GET /api/v1/users`, admin) shows
  the logins with their role, last login and open sessions; the last
  login is kept in `secrets/logins.json`.
- **Behind a reverse proxy.** The proxy terminates TLS and forwards to ESM
  on loopback. It must pass the `Host` header through unchanged (the
  `Origin` checks compare against it), that name must be listed in
  `public_hosts`, and `behind_tls_proxy` should be set
  so the session cookie is Secure and an `Origin` must say `https` (with it
  set, browser logins work only through the proxy). Do not set it without such a proxy: a
  Secure cookie is never sent over plain http, so browser logins would
  stop working. ESM takes the client address from the connection, never
  from forwarding headers: those can be forged unless ESM is told which
  proxies to trust, and it has no such setting. Behind a proxy or an SSH
  tunnel every client has the same address, so a limit per address would
  let anyone lock every user out with a few wrong logins. So when
  `behind_tls_proxy` is set, or a client connects from a loopback address,
  failed logins count per user name only, each is answered after the
  pause, and setup codes tried that way share one limit. A client that
  connects directly from an address of its own is also limited per
  address.
- **Failed authentications.** On every TCP listener (not the unix
  socket), a call that needs a login and comes without a valid one is a
  failed authentication: no credentials, a token that is wrong, unknown or
  deleted, a session that ended, an `Authorization` header that is not a
  bearer token, a session cookie on a listener that takes tokens only, or
  a call answered only on the socket. They count per client address (an
  IPv4 address, or the /64 of an IPv6 address), apart from the login's
  limit: at 60 inside a minute, every such call of that address is
  answered 429 `rate_limited` with `Retry-After`, without an audit entry
  or event, until the oldest of the 60 is a minute old; the refused calls
  count too, so a flood keeps itself refused. The 429 comes after the
  Host check and once the credentials of the call are found not valid,
  before anything else (the body is not read); the limit is looked at
  only then, so a call with a valid token or session is never refused by
  it and never waits for it. Guessing a token is not the concern (a
  token is 32 random bytes); the limit is about the load and the audit
  log, since a client that keeps its connection open can send thousands
  of tries a second. The login, setup and the page's login form are not
  limited by it (the page, and its script, take the 429 of
  `GET /api/v1/session` as "not logged in" and show the login), so it
  locks no user out. An honest client hits it only by retrying a wrong token about
  once a second for a minute. Behind a proxy or a tunnel every client has
  the proxy's address, so one client's flood makes the others without a
  valid login wait as well; their logins still work. What is recorded of
  clients without a valid login is bounded per address and minute, to at
  most 22 entries: the first 20 of its calls that the audit log takes (of
  its failed authentications only the first that the log would take, a
  change or a 403; its failed logins and setup codes, refusals of the
  login's limit, logouts without a session, changes to unknown paths),
  then one entry `audit.quiet`, and one entry `auth.limited` when the
  address is limited ("60 failed authentications from 192.0.2.7 within
  1m0s: ... answered 429 and not recorded until ..."). A login or setup
  that works is recorded whatever these bounds. Audit entries are the only events such
  calls make, so the event stream is bounded the same way.
- **Tokens and roles.** API tokens (`esm_` + 43 characters) are shown once
  and stored as SHA-256. Roles: `read` sees everything except tokens, the
  logins (`/users`), the audit log, backup downloads, the health check
  (`/box/doctor`, which binds every free port of both ranges for a moment;
  admins only, one at a time), and the server output and state reasons of
  instances that pass their passwords on the command line; `operator` sees
  those too and also starts, stops, restarts, updates, backs up, restores
  and downloads backups; `admin` does everything else (install builds,
  create, change, delete, secrets, tokens, the Steam Web API key, pruning). A
  fourth role, `site`, is for the token of a website's admin panel and
  stands beside that ladder (see [The site role](#the-site-role)). Tokens
  are never accepted in URLs.
- **Page headers.** Every reply ESM writes, of the page and of the API,
  errors and the router's own redirects included, carries a strict
  Content-Security-Policy (no inline scripts or styles, nothing from other
  origins, `frame-ancestors 'none'`), `X-Content-Type-Options: nosniff`,
  `Referrer-Policy: no-referrer` and `X-Frame-Options: DENY`.
- **Page files.** The page's templates, stylesheet and script are compiled
  into the binary, never read from the disk. Only the stylesheet and the
  script are served as files, under `/static/`; every other path is a
  screen or the page's 404. A folder is never listed. The router redirects
  a path with plain `.` or `..` segments or doubled slashes to its clean
  form; after that, a request path that has a `.` or `..` segment (written
  `%2e%2e`, say), a backslash (also `%5c`), a colon (a drive letter such as
  `/C:/Windows/win.ini`, or a Windows stream name), a segment that starts
  with a dot, or a control character gets 404, whatever files there are.

### The API listener

A control panel, a bot or a website on another machine or in a container
reaches ESM's API through the API listener, without a reverse proxy made
by hand:

```json
"api_listener": {
  "listen": "192.0.2.10:8743",
  "host_names": ["esm.example.com"]
}
```

- **Off by default.** Only an `api_listener` object in esm.json turns it
  on, and ESM never writes one: an esm.json without it reads as before. An
  older ESM refuses an esm.json with it (unknown fields are refused), so
  take it out before going back to one.
- **Where.** `listen` is one IP address of the box and a port; it has no
  default, and a host name is not bound. Every address of the box
  (`0.0.0.0`, `[::]`, an empty host) is refused unless `all_addresses:
  true` is set too, and then `host_names` must name what clients use (the
  Host check would take nothing else). The main listener's own address
  and port is refused. A test binary binds loopback only, as everywhere.
- **TLS, always.** Also on loopback: TLS 1.2 at least with Go's default
  cipher suites, HTTP/1.1. Plain http gets the HTTP server's own 400 and
  nothing of the API. The certificate is the operator's, `tls_cert` and
  `tls_key` (the server's own certificate first in the file, then its
  chain), read at start: ESM does not start when either cannot be read or
  the key is not the certificate's, and logs a warning when the
  certificate is not for every name of the listener or not valid now.
  Without them ESM makes one: ECDSA P-256, self-signed, valid for ten
  years, for the `host_names` (without ports; addresses as IP addresses)
  and the listen address when it is one address, for server
  authentication, without a key usage extension, kept in
  `secrets/api-listener.key` and `secrets/api-listener.crt` (0600, each
  written atomically). It is made once and served again at every start.
  It is made anew, and the log says why, when a file is missing or does
  not read, when the two do not go together, when it is not for every
  name of the listener any more (a name added to `host_names`, another
  listen address), or 30 days before it ends. A key that still reads is
  kept, so the public key pin stays the same and only the certificate's
  fingerprint changes. A name taken out of `host_names` makes no new one.
- **Pinning.** `GET /api/v1/box` (`api_listener.certificate`), the Box
  screen, `esm tls` and the start log give the certificate's SHA-256
  fingerprint (hex pairs with colons, as `openssl x509 -fingerprint
  -sha256` prints it) and its public key pin: `sha256//` and the base64
  SHA-256 of its DER SubjectPublicKeyInfo, the form curl's
  `--pinnedpubkey` takes. A client that pins the key (`curl -k
  --pinnedpubkey <pin>`) checks the key alone; one that also trusts a
  copy of the certificate file as its only issuer (`curl --cacert <copy>
  --pinnedpubkey <pin>`) checks the certificate and the host name too.
  From the command line, `esm --url https://... --pin <pin>` pins the key.
  Nothing of this is secret, so every role sees it.
- **Tokens only.** Without `page: true` the listener takes API tokens
  alone, each with its role, as on the main listener. A request with the
  session cookie and no bearer token gets 401 `tokens_only` (with both,
  the token counts); setup, login and logout get 403 `tokens_only`; the
  page, every path outside `/api/`, is not served (404). With `page: true`
  the page, its setup and its logins work there as on the main listener,
  and always as https: the session cookie is Secure, an `Origin` must say
  `https`, every change needs the CSRF token. Sessions are ESM's own, so a
  session made on one listener is good on the other, as far as a browser
  sends its cookie there (it sends it only to the host it got it from).
  The calls answered only on the unix socket stay refused (403
  `socket_only`) whatever the token or session.
- **Host check.** The API listener takes the `host_names` entries (`host`
  for any port, or `host:port`) and its listen address, with or without a
  port; nothing else, `localhost` neither unless it is listed (421
  `misdirected_request`). The main listener's loopback names and
  `public_hosts` are not the API listener's, and its `host_names` are not
  the main listener's.
- **Limits.** What [API overview](#api-overview) says holds there the
  same: the header, body and reply limits and deadlines, the idle
  timeout, at most two log downloads at once (both listeners together),
  one health check at a time, the audit log. Failed logins (with `page:
  true`), setup codes and password changes count against the same limit
  as on the main listener, per user name and per client address. Its
  clients reach it directly, so `behind_tls_proxy`, which leaves the
  address out of that count on the main listener, does not apply to it;
  the client address is taken from the connection, never from forwarding
  headers, there as everywhere. [Failed authentications](#logins-and-exposure)
  count per address on both listeners together, with the same bounds on
  what is recorded; the API listener also ends the connection after a 401
  or a 429 (`Connection: close`), so every try there costs a TLS
  handshake of its own.
- **Shutdown.** When ESM ends, every listener stops taking requests at
  once; event streams end first, and each listener then waits for its own
  open requests, the API listener as the main one.

### The site role

`site` is the role of the one token of a website's admin panel: a separate
app, on this box or another machine, that manages ESM through the
[API listener](#the-api-listener). The website signs its employees in
itself and decides what each may do; ESM sees only its token. So the role
holds what such a panel needs and nothing that amounts to full control of
the box.

- **Tokens only.** An admin makes one with `esm token create --role site
  --name panel` or `POST /api/v1/tokens`. A login cannot have the role: it
  cannot be made with it, and a login that `users.json` names with it
  (made by hand) is refused at login (403) and gets no session.
- **What it may do.** Everything the operator role may (every call the read
  role may, among them looking for a newer ESM release with
  `POST /api/v1/box/release-check`; start, stop, restart, update an
  instance to an installed build, back up, restore, download a backup,
  logs, events, jobs) and these calls more: `PATCH /api/v1/instances/{name}`
  with the fields of a panel only (below); `POST /api/v1/instances` with
  the same fields, the name, the build and `official` only;
  `DELETE /api/v1/instances/{name}` without `purge_backups`;
  `PUT /api/v1/instances/{name}/secrets` with the two passwords only;
  `POST` and `DELETE /api/v1/instances/{name}/steam-token` (see
  [Official instances](#official-instances-and-steam-game-server-accounts));
  `POST /api/v1/builds` with a Steam source only, `POST /api/v1/builds/prune`
  and `POST /api/v1/box/self-update` without `exit_anyway`.
- **Jobs.** It looks at them like every role. `DELETE /api/v1/jobs/{id}` is an
  operator call, so it passes the route's role check; the call then asks for
  the role that starts the job, and the site role starts an install from a
  Steam source and no other install, so it cancels those (and is told 409
  `not_cancellable` of an update, which it starts but cannot cancel; see
  [Jobs](#jobs)).
- **What it may not (403).** Tokens (list, make, revoke), logins, the audit
  log and its events, the Steam Web API key (`/api/v1/steam-api-key`, even
  whether one is set), a Steam password, deleting a build, the health
  check, and the call that only the unix socket answers. Most of the calls
  above are open in part. Creating an instance takes the fields of a panel,
  `name`, `build` and `official` only (403 `forbidden` for any other key,
  the same two checks as for a change, below): so a server the site makes
  has no `extra_args`, `limits`, `secret_delivery`, `ports` (they are
  picked) or `bind_ip` (it binds every address, the default). Deleting one
  with `purge_backups: true` is 403 `purge_backups_admin_only`: the backups
  stay the admin's to remove. Setting secrets takes `server_password` and
  `admin_password` only: the announcements, problem report and Steam login
  tokens are 403 `secret_admin_only` (a key, a null too, checked twice like
  the fields of a change; a test classifies every field of the request), and
  a panel gets an instance a Steam login token with `steam-token` instead,
  from an account ESM makes (which replaces a token an admin set by hand,
  on purpose). `PATCH` (next bullet), `POST /api/v1/builds` with a folder, an archive or an
  https address, which is a program that runs with ESM's own rights (see
  [Builds](#builds)), is refused: only a source `steam:<name>` goes on, and
  that one names a source the admin put in `esm.json`; the check reads the
  source the way the install does, so nothing that the install would take
  for a folder or an address passes it. And `POST /api/v1/box/self-update`
  with `exit_anyway` true is refused, so that ESM never stays down because
  of the site: the check is on the request that the update then runs with.
  Each refusal is an audit entry (`instance.create`, `instance.change`,
  `instance.delete`, `instance.secrets`, `build.install`,
  `box.self_update`) like any refused call.
- **What it may change of a server.** `PATCH /api/v1/instances/{name}` takes
  these fields from it: `display_name`, `max_players`, `listed`, `rules`,
  `auto_update`, `update_max_wait`, `autostart`, `restart_on_crash`,
  `schedule`, `backup`, `map`, `world`, `cluster` and `channel`. A body
  that has any other key is refused with 403, which names the key (up to
  five of them) and lists the fields it may change, and nothing in it is
  changed, those it may change included: `extra_args`, `limits`,
  `bind_ip`, `ports`, `secret_delivery`, `build` (which is changed by an
  update), `weave_data`, `share_tribes` and `confirm_share_tribes` (see
  [Weave Data](#weave-data)), and every field added to the call later. Those reach the
  server's command line or the box, and stay the admin's. The list is an
  allow list, `sitePatchFields` in `internal/api/site.go`, checked twice.
  First on the keys exactly as the caller wrote them, before anything is
  decoded: a key that only differs in case, is a null, or is no field at
  all is refused as well, and so is a body that is not exactly one JSON
  object (400), never left to the decoder. Then on the request that was
  decoded, the one that is applied: a field that is set and not on the
  list is refused. So whatever way a body is read, nothing off the list
  reaches the instance. A test reads the JSON names of the request's
  fields by reflection and fails until each of them is classified, so that
  a new field is closed to the site role until someone decides otherwise.
  An admin is not limited.
- **A change with `If-Match`.** A site token's change may carry `If-Match`
  like an admin's (see [Revision and If-Match](#revision-and-if-match)); the
  header is no field, so the list above does not know it. Both checks of
  the body run first, so a field the site role may not change is 403
  whatever `If-Match` says: the revision it names, an old one, `*`, a
  malformed one, or none, with the same answer each time. Only after that is
  the header's form checked (400) and the revision compared (412). The same
  holds for `PUT .../secrets`: a token in the body is 403 whatever
  `If-Match` says.
- **Beside the ladder.** `site` is not a step between `operator` and
  `admin`. `auth.Role.Allows` says that it includes `read`, `operator` and
  itself and nothing more (`admin` includes it), so a route that needs
  `admin` stays closed to it; the calls above are opened by name in
  the route table (`rs` in `internal/api/api.go`, `Route.Site` in
  `api.Routes()`), and a new route is closed to it unless it needs no more
  than `operator`. A test calls every route with a site token and lists
  what each answers, so that a new route has to be decided on. The Box
  screen's form that makes a token offers the role, with a hint of what it
  is for.
- **The acting user.** A site token may send `X-ESM-Acting-User: <name>`,
  the employee the call is for. ESM writes it in the audit entry of the
  call, refused calls included, as `actor.acting_user` beside the token's
  id (`"actor": {"kind": "token", "id": "tok_...", "role": "site",
  "acting_user": "jane"}`), and in the event stream's audit events, which
  only admins get. It is a note and nothing else: it is never used to
  decide anything, and ESM does not know whether the website told the
  truth. It is read from tokens of the site role only; for any other
  caller (the other roles' tokens, a login, the socket) it is not looked
  at and not an error. From a site token, up to 64 characters (not bytes)
  of letters, marks, numbers, punctuation, symbols and plain spaces are
  taken as written (no decoding); an empty value is none; a longer value,
  a control character (a line break and a tab too), a character that
  does not print (a no-break space, a mark that turns the text around),
  bytes that are not UTF-8, or the header sent twice are refused with 400
  `bad_acting_user` before the call is made. Like any call refused after
  the token was known, a call that would change something is recorded as
  failed, with the token and nobody to act for; a read is not recorded. A
  refused header is not a failed authentication: the token was valid.
  (Most control characters, and the delete character, never get that far:
  the HTTP server answers a header with one with a bare 400, to any
  caller.) Like any text of an entry it is scrubbed of what looks like a
  token or a password switch.

## The web page

- **Plain HTML from the service.** Each screen is an `html/template` file
  (one per screen, plus a shared layout) in `internal/page`, made on the
  server. One stylesheet (`/static/esm.css`) and one small script
  (`/static/esm.js`), no framework, no build step, nothing loaded from
  another origin. No inline script or style, no `style` or event handler
  attributes: the Content-Security-Policy above holds for every page.
- **One look.** Every screen is made of the same few parts of the
  stylesheet: one spacing scale, panels with their heading inside (a
  section of several panels or a table has it above), buttons of three
  kinds (the main action of a screen, form or card; a plain one; and one
  that stops, removes or replaces something), fields with a one-line hint
  and, where there is more to say, a native `<details>` ("More") that needs
  no script, tables that scroll sideways inside their box, and notices that
  say in a word what they are (note, warning, error) as well as by colour.
  On a phone the menu is above the content, everything is one column, and
  every control stays at least 44 px tall.
- **A client of the API, nothing more.** A screen gets its data by calling
  the API inside the process, as the browser's user (the same cookie or
  token, so the same roles and the same refusals), and decodes the same
  answers any client gets. It never reads ESM's state another way. What a
  screen needs and the API did not give was added to the API first.
- **Changes.** The script makes every change with `fetch` to the API,
  sending JSON and the `X-CSRF-Token` header. The CSRF token is in a
  `<meta name="csrf-token">` tag of each page; it is the session's own
  random value, never the session id, which stays in the HttpOnly cookie
  and is never part of a page. After a change the page reloads with a
  notice from a fixed list.
- **Live.** Screens follow the API's event stream (state, and log lines
  where a log is shown; audit entries on an admin's dashboard). A browser's
  EventSource gives up after an HTTP error (a 401 when the login ended, a
  502 from a proxy while ESM restarts), so the script closes the stream on
  every error and opens it again itself, waiting longer each time (1 s
  doubling to 30 s, with jitter); when the API says the login is gone
  (401) it goes to the login. After a gap it reads the state and the log
  again, since events missed meanwhile are not sent again. A log on the
  page keeps at most 2000 lines.
- **Logging in.** Without a login every screen sends the browser to
  `/setup`, which is the first-run form while no admin exists (setup code,
  name, password twice) and the login after that. Where the browser goes
  after logging in is checked to be one of the page's own paths. The login
  form says how a forgotten password is set anew (`esm user passwd` on
  the box), and the Box screen has the form that changes the login's own
  password (current password, the new one twice; see
  [Logins and exposure](#logins-and-exposure)).
- **Roles.** Every screen shows what the caller's role may see and offers
  only what it may do. The read role sees the API's notice in place of the
  server output of an instance that passes its passwords on the command
  line; every role sees that instance's UNSAFE warning.
- **Honest gaps.** The page shows only what the API returns and says where
  ESM cannot know something yet: CPU use per server, memory on Windows, the
  player list (only the count from the status file), presets of game
  settings, the Steam runtime files, the steps of an update under way and
  the result of the last update with a way back (ESM records neither),
  whether players can reach the box from outside, and a budget for all
  game servers together.
- **Weave Data.** A server's settings screen has two boxes under Basics,
  Weave Data and shared tribes, with the warning of shared tribes in full
  beside the second. Saving a change that puts shared tribes in force
  gets the API's refusal (409 `share_tribes_unconfirmed`); the script then
  asks with that warning (`window.confirm`) and sends the change again with
  `confirm_share_tribes`, on the same revision, only on a yes. The Clusters
  screen marks the servers with Weave Data or shared tribes on and names
  each cluster's newest snapshot. There is no button that puts a snapshot
  back or downloads one (see [Weave Data](#weave-data)).
- **Game settings.** A server's settings screen has a field for every
  setting of the [catalog](#game-settings), by group, made from
  `GET /api/v1/game-settings`: a choice for a `bool` or an `enum` (with
  "Game default" first), a number field with the range, a date field, a
  text field, each with its help and default: the help's first sentence
  under the field, the rest with the range, the default and the switch
  behind "More". At most two fields share a row, one on a phone, and each
  group is a panel of its own, with links to the groups above them. An
  empty field is a setting not set. The world rules carry the note that the game applies them at every
  start. A value set in another spelling than the field writes (`true` for
  `True`) is kept as it is, and a stored value the catalog does not accept
  is shown as text with the reason, so saving never rewrites it. (A game
  setting stored empty shows as not set, and a save leaves it out: it is
  left out at a start anyway.) The three tokens are write-only fields like
  the passwords. Rules outside the catalog are listed apart ("Other
  settings"), as name and value. A save sends the whole rules map, as the
  API wants; which rules it holds is decided in one function of the script
  (`saveRules`: a game setting left empty is left out, every other rule
  goes as it is unless it is removed), which the page tests run with node
  where node is installed.
- **Saving settings is conditional.** The settings form carries the
  `revision` of the server it was made from (`data-revision`) and sends it as
  `If-Match` with its change: first the settings (`PATCH`), then the
  passwords and tokens (`PUT .../secrets`, if any is typed), the second on
  the revision the answer to the first gave, so a save does not refuse
  itself but any other change that came between does. Two admins in two
  tabs, the page and a website, or the page and a script, cannot overwrite
  each other. When the API answers 412 `changed` nothing more is sent, no
  restart is made, and the page shows a notice made of the page's usual
  parts (a warning, a button; no inline style) that says plainly that the
  settings changed meanwhile: that nothing was saved, or that the settings
  were saved and the passwords were not, when they changed between the two
  calls. Its button loads the page anew (not a reload, which a browser may
  fill with the values typed before), and the form has `autocomplete="off"`
  for the same reason: a stale value put back by the browser would be saved
  over the other admin's change under the new revision. The two calls and
  the notice's choice are `settingsSave` and `changedNotice` in the script,
  which the page tests run with node where node is installed. The other forms
  of the page that change settings (the backup policy and the timed
  restarts, which send one small field each) send no `If-Match`.
- **Updates, builds and backups.** What these screens show is made from
  what the API returns, with a few values worked out from it in
  `internal/page` (no endpoint, answer or action was added for them).
  - A server's *Update* card on its Overview has its current build, the
    newer build when the Steam source it follows has one, and one status
    in a pill, the first of these that holds: *Update failed* (the last
    automatic update, `update.last_error`), *Waiting* (a newer build waits
    for the players to leave, or for a pause after an update by hand:
    `update.waiting`), *Update available* (`update_available`), *New
    build, checked at next start* (`status.update_unverified`: an automatic
    update switched the build of a stopped server), or *Up to date*. The
    Dashboard shows the same pill for every server. The update form lists
    the builds of the server's channel newest first, with the build the
    server runs marked and not to be chosen, and starts on the newest build
    (the Steam source's own newest when the server follows one) unless the
    server runs it; then nothing is chosen. "N builds behind" is said only
    for a build made by a Steam source, where the build id says which build
    is newer: the page counts the installed builds of that source with a
    greater id. For any other build there is no order but the order of
    installing, so nothing is said.
  - *Builds* come newest first (installed last first); each channel's
    newest build carries a *Newest* badge. A build is *Running on* the
    servers that run it, *Kept for rollback* for the servers that only keep
    it (`used_by`), or *Unused* (its row dimmed); the commit is in the
    tooltip of the version. "Remove unused builds" says what it frees: the
    sizes of the builds that no server runs or keeps, which is what the
    prune removes. Installing is three tabs (a folder, an archive or web
    address, Steam) made of plain radio buttons and their labels, so they
    need no script, under the warning to install only builds one trusts.
    The Steam tab lists the sources from `GET /api/v1/steam`, as
    `esm steam list` does: name, branch, channel, when SteamCMD last ran,
    the newest build id and, for an admin, the same install that
    `esm build install steam:<name>` makes. The Steam runtime files are
    folded at the bottom.
  - *Backups* start with a strip: the last backup and how long ago, the
    next scheduled one (only when the scheduler has planned it:
    `scheduled.backup`), how many are kept of the policy's `keep` with a
    bar, and their size together. The list is grouped by day (Today,
    Yesterday, Older: calendar days in the box's own time zone, which the
    schedules use), with the reason as a coloured tag, the newest marked,
    and the backups that the next backup made would remove dimmed and
    marked *Goes next*: the policy keeps the newest `keep`, the new one
    among them, so that is the oldest when the list holds as many backups
    as the policy keeps, and more when it holds more.
    A world save ESM did not see is a warning mark with its explanation. The
    Restore notice is a note, since the confirmation says it again, and the
    policy form is folded behind a line that says it ("every 6 hours, keep
    the newest 10"). *Back up now* is in the head of the screen, for
    operators.
- **Health check on demand.** The Box screen runs the health check
  (`GET /api/v1/box/doctor`) only when an admin asks, because it test-binds
  every free port of the ranges; other roles are told it needs the admin
  role. The Builds screen offers installing only to admins.
- **API listener.** The Box screen's Access card says whether the
  [API listener](#the-api-listener) is on and where; when it is, a card
  of its own shows what it takes, its host names, its certificate (made
  by ESM or the operator's, until when, the file) with the SHA-256
  fingerprint and the public key pin, and how a client pins it, to every
  role, as `GET /api/v1/box` does.
- **Release check by hand.** The Box screen's ESM version card shows the
  newest release, when ESM last looked and what failed, if anything. Its
  "Check now" button (every role, while `update_check` is on) calls
  `POST /api/v1/box/release-check` and then loads the Box screen again
  with a notice (a new look, a result less than a minute old given again,
  or GitHub's request to wait, whose time the card's note names), without
  `?check=1`, so that a health check on the screen is not run again
  unasked. An admin then gets the update button if the newest release is
  newer.
- **Fonts.** The system's own fonts: a narrow sans-serif for headings, a
  plain one for text, a monospace for numbers and logs. No font files are
  shipped. Fonts under an open licence can be added later as `.woff2`
  files next to the stylesheet, with their licence texts, and an
  `@font-face` rule; the policy already allows fonts from the same origin.
- **Phones.** Every control is at least 44 pixels tall; the side menu moves
  above the content, card grids reflow, and wide tables scroll inside their
  box.

## Command line

```
esm [--root DIR] [--json] [--url URL [--token TOKEN] [--pin PIN]] <command> [arguments]

serve | doctor [--bind IP] | tls | version [--check] | update-self [--force]
service install [--force]
list | status [name]
create <name> [--build V] [--channel C] [--map M] [--world W] [--display-name N]
       [--cluster C] [--game-port P] [--query-port P] [--bind IP] [--max-players N]
       [--set Key=Value ...] [--arg -X=Y ...] [--secret-delivery file|command_line]
       [--official] [--weave-data [--share-tribes [--confirm-share-tribes]]]
delete <name> [--purge-backups]
start | stop | restart <name>
secret <name> server-password|admin-password|announcements-token|problem-report-token|
       steam-login-token [--clear]
       (the value on standard input)
steam-token <name> create|replace|delete
steam-api-key set|clear|status   (set: the key on standard input)
game-settings [--group access|world|chat|reports|cluster]
weave-data <name> on|off [--share-tribes=true|false] [--confirm-share-tribes]
cluster-snapshots [--cluster C]
logs <name> [-n N] [-f] [--console]
build install <folder|archive|https-url|steam:<source>> [--sha256 HEX] | build list | build prune
build manifest <folder> --version V [--channel C] --executable linux=<path> [--default-map M] [--commit C]
steam list | steam password <name> [--clear]   (the password on standard input)
update <name> --to <version>
backup <name>
restore <name> <backup-id>
jobs [--state running|done|failed|cancelled] [--target T] | job <id>
token create --role read|operator|admin|site [--name NAME]
user list | user passwd <name>   (asked twice without echo, or one line of standard input)
```

With `--url` the command line talks to an ESM elsewhere with an API token,
best given in `ESM_TOKEN` (a `--token` argument shows in the process
list). `--url` must be https, except to this machine (`localhost`,
127.0.0.1, `[::1]`): over plain http the token would cross the network in
clear. `--pin sha256//...` trusts the https `--url` by the public key pin
of its certificate alone, as `curl -k --pinnedpubkey` does: the way to
the [API listener](#the-api-listener) with a certificate ESM made, which
a client does not trust by itself. `tls` prints the API listener, its certificate and its
two fingerprints (from `GET /api/v1/box`), and only reads.

Every command prints one result line, or one JSON object with `--json`, and
exits 0 or 1. Errors go to stderr (with `--json`, to stdout as an error
object). `logs` prints the log lines themselves, and `game-settings` a
table of the [game settings](#game-settings): key, type, default, what is
allowed, and whether a setting is a caution or a secret; a group's title is a
row of its own, so the world rules stand under theirs.
`create --set Key=Value` is checked against the catalog by the API like
any other change. `create`, `list` and
`status` print the warnings of an instance in words; one that passes its
passwords on the command line is marked UNSAFE. `doctor` works without a
running service: it checks the root, the config, the listen rule, free
ports, disk space, the supervisor (with systemd lingering), the socket and
which instances pass passwords on the command line, changes nothing, and
adds the service's own view when a service answers. It checks free ports by
binding each one for a moment on all interfaces, or with `--bind IP` on
that address only (the tests use 127.0.0.1).

Passwords and tokens are set through the API
(`PUT /api/v1/instances/{name}/secrets`); `esm secret` reads the value from
standard input, never from an argument, which would end up in the shell
history and in the process list. So does `esm steam-api-key set`.
`esm delete` refuses a running instance (409) and prints a WARNING with the
Steam id when the instance's Steam game server account was not deleted.
`esm weave-data` turns Weave Data of an instance on or off and, with
`--share-tribes`, shared tribes; a change that puts shared tribes in force
is refused with the warning and the flag to add until it is repeated with
`--confirm-share-tribes`. `esm cluster-snapshots` says in one line how
many snapshots there are, of which clusters, and the newest of each
(`--json` for the list).

`serve` logs JSON to stderr. On SIGINT or SIGTERM it stops accepting
requests, ends event streams, stops watching and scheduling, flushes the
audit log, removes the socket, and leaves game servers running.

On Windows the SIGINT is a Ctrl+C or Ctrl+Break in the console of
`serve`. A process there can start with Ctrl+C turned off: one started
with `start /b` or in a new process group, and one started by a process
that has it off (a program run in the background from Git Bash is one).
`serve` turns Ctrl+C back on for itself when it starts, as Go does on
Linux for a SIGINT it was started with ignored. The trade-off: an ESM
started in the background of a console now ends when Ctrl+C is pressed in
that console, like one in the foreground. (`esm logs -f` does the same.)
Game servers are not affected: they run without a console, in a process
group of their own, so no Ctrl+C reaches them.

## Safety rules

1. Never run as root.
2. Never write outside the root.
3. Never touch a process or unit ESM did not start.
4. Never put secrets in responses, logs, audit entries or URLs, and never
   on a command line unless an instance is set to that in so many words.
5. Never listen beyond loopback without TLS.
6. Never install a build whose files do not match its manifest.
7. Never change the firewall.
8. Stopping ESM never stops game servers.

## The real server

Everything ESM assumes about the Echoes of Durinn dedicated server is in
[`internal/gameserver`](../internal/gameserver/gameserver.go); values there
are marked CONFIRMED or UNCONFIRMED. A first real server ran on a Linux host
(one server on the box) and confirmed the following.

**Confirmed**

- The command line: the map first, then exactly `-unattended -Port=
  -QueryPort= -ServerName= -WorldName= -MaxPlayers= -ListInBrowser=
  -UserDir= -abslog=`, with the build folder as working folder. Every game
  setting also works as `-Key=Value`. (ESM now passes `-SteamServerName=`
  besides, which no real server has run with yet; see below.)
- **Never `-MULTIHOME`.** With it the server advertises its bind address
  where its Steam identity belongs; players see it in the server list but
  cannot join. ESM never passes it, refuses it as a rule or extra argument,
  and does not give a configured `bind_ip` to the server. Without it the
  query socket listens on every address; the firewall filters.
- Ports: only the query port (UDP) needs to be reachable from outside. The
  game port has no socket; joins go through Steam's relay, outbound.
- The Steam client libraries (`steamclient.so`, 64-bit, and
  `libsteamwebrtc.so`) are not part of a server build; the server finds
  them through `LD_LIBRARY_PATH` (`steam_runtime_dir`).
- Without a Steam login token the server logs on to Steam anonymously and
  logs a server id that is new at every start.
- A non-Shipping server writes `steam_appid.txt` next to its binary at
  start, so a shared read-only build needs the file put there first.
- `-UserDir` is honoured: saves go below `<UserDir>/Saved/SaveGames/`, with
  the game's own older copies beside them, and an autosave every 5
  minutes. A new build never touches them.
- One SIGINT: the server saves and exits cleanly within 2 to 3 seconds
  (exit code 130), with or without players; the next start resumes the
  world, players' characters included.
- The ready (session registered), save and logon lines described in
  [Life cycle](#life-cycle).
- `systemctl --user` works for the server's account, but user units stop at
  logout unless lingering is on.
- Memory and files: about 0.6 GB resident while idle and up to about 2.2 GB
  at peak with one player; about 60 open files. Plan at least 3 GB of memory
  per server (a `limits.memory_max` well below that will end it), and more
  for more players: how it grows with players is not measured yet.

**Still UNCONFIRMED**

- What SIGTERM does (ESM never sends it).
- Whether the server accepts a pre-placed, read-only `steam_appid.txt`.
- Two or more servers on one box (told apart by their ports only), and a
  query port other than the default.
- Whether a loose per-server config file next to the build is read; ESM
  passes every setting on the command line instead.
- `-SteamServerName=` on a real host. The game's Steam session code takes
  the name it gives Steam from it (only without it from its engine
  configuration) and cuts a name of 64 characters or more to 63; ESM
  passes the server name there exactly as it passes `-ServerName=`, at
  most 63 bytes when it is set or changed from this version on (one of 64
  bytes stored earlier is passed as stored). No real server has run with
  it yet: that a name with a space arrives whole (it does for
  `-ServerName=`) and that the name shows in the public server list are
  not seen.
- The password and token switches on a real host (`-Password=`,
  `-AdminPassword=`, `-AnnouncementsToken=`, `-ProblemReportToken=`,
  `-SteamLoginToken=`; the test server ran with neither password).
- The Steam login token: that a server given one (`steam_login_token` in
  the secrets file, or `-SteamLoginToken=`) logs on to Steam with it
  instead of anonymously, and keeps the same server id from start to
  start. No real server has run with one yet.
- The secrets file on a real host. The game reads it (game source, EchoesOfDurinn#571:
  `-SecretsFile=` and the members of [In a file](#in-a-file-the-default));
  no real server has yet been seen taking its passwords and tokens from it.
- `-ClusterId=<cluster>`: ESM passes an instance's cluster this way (not
  passed without one). The game's reader of it (EchoesOfDurinn#649) is not
  released yet; a server without it reads it as a switch it does not
  know. A cluster set or changed follows the rules for values on the
  command line, and the switch is ESM's own (a rule or extra argument may
  not name it).
- Weave Data (`-ClusterEnabled=True`, `-ClusterDir=<root>/clusters`,
  `-ClusterShareTribes=True` and the `-Cluster<Key>=` tuning rules; see
  [Weave Data](#weave-data)): the game's reader (EchoesOfDurinn#668) is not
  released yet, and no two real servers have shared a folder through ESM.
  The game's names and limits are taken from its source
  (`DurinnClusterConfig.cpp`).
- Steam's Web API (`IGameServersService`) as ESM calls it: no test has
  called the real one (see
  [Official instances](#official-instances-and-steam-game-server-accounts)).
- The exact place of the save line's words in their line, and the log
  categories of the lines ESM reads.
- The status file (the real server writes none; ESM relies on the log
  line, then the query probe).
- Whether the server answers A2S_INFO before it has registered its session
  (ESM checks the log line first), and whether it answers on the box's
  loopback address (seen answering from outside the box).
- How to stop a server politely on Windows, and Windows hosts at all.
- Long uptimes, more than one player, admin login, and an automatic warning
  to players before a stop (there is none; a stop is immediate).

The fake server used by the tests follows these assumptions, with one
difference on purpose: it binds the query port on 127.0.0.1 only, where a
real server listens on every address. It also gives its ready signals (the
status file, the ready line) only once its query port answers, so a test
that asks the query port the moment it sees either gets its answer. When a
real host proves an assumption wrong, it changes in the adapter and the
fake, and nowhere else.

## Phases

- **Phase 0 (this):** the service, the command line, the API, builds,
  instances, backups, and tests against the fake server.
- **Phase 1:** the web page (server-rendered HTML over the API).
- **Phase 2:** the real server: the adapter follows the facts confirmed on
  a real host (see [The real server](#the-real-server)).
- **Phase 3:** signed releases and self-update, ESM as a systemd user
  service, builds from Steam with SteamCMD, automatic updates.
- **Later:** player controls, Windows hosts (planned for the first public
  release).

## Known limits

- **No reconciliation with Steam.** ESM checks the Steam Web API key with
  `GetAccountList` but does not compare that list with its instances: an
  account deleted or reset in Steam by hand, one left by an older ESM (see
  [Official instances](#official-instances-and-steam-game-server-accounts)),
  or one whose `CreateAccount` answer was lost (a timeout after Steam made
  it) is not found by ESM. Look for the memos `esm:<instance>` in Steam's
  game server account list.
- **No limit on making accounts.** Nothing bounds how many official
  instances or new accounts a caller (the site role among them) makes, or
  how fast; Steam has its own limit of game server accounts per owner, and
  ESM reports its refusal as `steam_failed`.

- **Jobs are lost when ESM ends.** They are kept in memory only (see
  [Jobs](#jobs)): after a restart of ESM, a panel that was following a job
  gets 404 for it and has to look at the instance, the builds or the box to
  see what became of the work. A job that was running when ESM ended is not
  resumed. ESM's own update, which ends ESM, is such a job by design.
- **Passwords can be confirmed by an admin.** A setting that contains an
  instance's password is refused (422 `password_in_settings`), so an admin
  can test a guess by putting it into, say, the display name. Admins set
  the passwords anyway; the API still never shows them.
- **Users and sessions.** There is no way yet to add or remove a login
  (there is the one made at setup), or to end a single session other than
  one's own (by logging out): a change of a password ends the login's
  other sessions, a reset all of them, and restarting ESM ends every
  session.
- **The socket on Windows.** Windows has no mode 0600 for the socket file
  and ESM sets no ACLs, so the socket is as private as its folder's ACL.
  The same holds for the key of the certificate ESM makes for the API
  listener (`secrets/api-listener.key`).
- **Clients without a valid login are bounded per address.** An attacker
  with many addresses (a botnet, or many IPv6 networks) gets the bounds of
  [Failed authentications](#logins-and-exposure) once per address, so the
  audit log still grows with the number of addresses, by up to about 22
  entries a minute each. The limit keeps at most 65,536 addresses; when
  it is full, each new one makes room with a look at all of them under
  the limit's lock, so a flood from that many addresses slows the answers
  to other callers without a valid login. Callers with a valid token or
  session never wait for it: the limit is looked at only for a call whose
  credentials are not valid.
- **The API listener.** It takes no client certificates: a token is all a
  client shows. Its certificate is renewed
  only at a start (30 days before it ends), so an ESM that runs for the
  whole of those 30 days serves it until it ends. A certificate ESM made
  is self-signed, so every client has to pin it or trust a copy of it.
- **A server that does not stop is left running.** After `stop_timeout` ESM
  reports `stop_timeout` and does nothing more; ending the server by force
  is the box owner's call. While it runs, a new start of its instance is
  refused.
- **The status file is the fake's.** A real server is seen ready through
  its log line or, failing that, its answer to A2S_INFO.
- **A stop from outside ESM counts as a crash.** A server stopped with
  `systemctl --user stop` (or ended any other way ESM did not ask for) has
  crashed as far as ESM can tell, and with `restart_on_crash` it is started
  again.
- **Nothing watches a server after a stop timeout.** The instance stays
  `failed` until someone stops it again, even if the server exits on its
  own in the meantime.
- **`bind_ip` limits ESM's port checks only.** A port free on that address
  may still be taken on another one, where the server also listens.
- **Separate arguments are not a boundary for the real server.** ESM hands
  a server each setting as its own argument, but an Unreal server joins its
  command line back together and searches it for switches. ESM refuses
  quotes, `MULTIHOME` and white space followed by `-` in every setting that
  goes onto the command line (see [Instances](#instances)), and a value
  set from now on follows the rules in [Game settings](#game-settings).
  By how a value is built, those rules keep out of a value every switch
  the engine finds by a name and `=`, whatever its name and quoted or not
  (a value holds no `=`), and every switch its usual lookup finds written
  alone after white space in the line, on a Linux and on a Windows host.
  They do not keep out, by how a value is built, a name that the engine
  looks for as plain text without an `=`, nor a `/Name` after a space
  inside a value with a space: the usual lookup does not look inside
  quotes, but on Windows one piece of the engine reads the single
  arguments without their quotes (for what it hands on to the crash
  reporter). For those ESM has a list of the names it knows, taken from
  the engine the server builds are made with: what its own runtime code
  and its Steam plugins search for on a Linux or a Windows host. A name
  that a later engine, another plugin or the game itself searches for is
  not on it, and neither is a name that such code looks up without an `=`
  at the start of a word. Two names of that kind that the engine's source
  has for other plugins and platforms are plain words (`game`,
  `iterative`), which no list could refuse. Whether a rule key, or the
  name of an extra argument, ends in the name of a switch that is not on
  that list is not looked at: `XPort` is not `Port` to the engine's usual
  lookup, which wants the start of a word, but code that searches the
  line for `Port=` as plain text finds it at the end of the longer name
  too. The one search of that kind known in the engine's source asks
  whether a run is one that fills its asset cache; ESM does not check
  for it. The model of how the server reads its command line comes from
  the engine's source and is what the tests and the fake server follow;
  it is not yet checked against a real server. A value stored before is
  not checked again: an empty one is left out, one with an en dash keeps
  the server from starting (409 `command_line_unsafe`), any other is
  passed as it is, with the warning `unsafe_stored_settings`.
- **What ESM itself puts on the command line is not checked.** The
  folders (`-UserDir=`, `-abslog=`, the secrets file) come from ESM's
  root and the instance's name, the program from the path of the build,
  and the map of an instance that names none from its build's manifest.
  Only a new instance's name is checked, and only for the names on the
  list. A root or a build whose path holds an `=`, a double quote, a
  space followed by `-` or one of those names is read by the server like
  any such value. An en dash in the folders is the one thing ESM looks
  for: it does not start the server then (409 `command_line_unsafe`).
  Choose plain paths; `esm doctor` does not look at this.
- **The room left for a start script is a judgment.** ESM keeps 256 of
  the 16383 characters the engine starts with free for what starts the
  server to add to the line, and does not know what a build's start
  script adds; a script that adds more can still take a stored line of
  up to 16127 over what the engine starts with.
- **A map that is the game's own name.** The engine takes an argument
  that is exactly the name of the game's project, or of its project file,
  for the game itself and drops it from the line. ESM does not know that
  name: an instance whose `map` is set to it starts with the build's
  default map.
- **Some passwords cannot go on the command line.** In the compatibility
  mode a password or token follows the rules for every value there (see
  [Passwords](#passwords)): one with an `=`, a double quote or a `-` and a
  letter after a symbol, say, works with the secrets file only.
- **Some harmless text is refused.** The rules cannot tell a switch from
  what only looks like the start of one. No value holds `=`; `[EU]-Alpha`
  and a `-` before an ASCII letter after an accented one are refused
  (` - ` with spaces is fine); an emoji joined with a zero width joiner is
  refused with the format characters, the class the joiner belongs to.
- **A world rule left empty replaces the saved one.** The game applies the
  world rules at every start, and ESM passes none for a rule that is empty
  or not set, so the game uses its default and that replaces the value
  saved with the world. ESM does not edit a world's saved rules.
- **No overrides of the engine's configuration files.** `-ini:`,
  `-iniFile=` and `-CustomConfig=` are refused as extra arguments and as
  rules, so the build's
  own tuning (its configuration files) cannot be changed per instance
  through ESM.
- **The catalog follows the server builds it was written for.** A setting
  of a newer server build that the catalog does not know yet is a plain
  rule, passed as it is and not checked; a setting the server no longer
  takes is still checked and passed until the catalog changes.
- **Chat that imitates a log line.** ESM only takes lines that carry the
  engine's full prefix with the words right after the category (and an
  optional verbosity). Should the game ever log what a player types right
  after the category, such text could pass for one of those lines.

- **The player check and the stop are still two steps.** An automatic
  update asks the query port again right before the stop; a player who
  joins in the moment between that answer and the stop is disconnected.
- **Automatic updates are not instant.** A new Steam build is seen at the
  source's next check (`check_every`), and an instance acts on it at the
  scheduler's next tick (15 seconds).
- **SteamCMD's words are assumed.** That a wrong branch password shows as
  "Invalid Password", that `StateFlags` bit 4 means fully installed, and
  that a quoted `force_install_dir` path with spaces is read as one word
  are UNCONFIRMED on a real host (the fake SteamCMD follows them).
- **Links in a Steam app are refused.** A depot that holds symbolic links
  cannot be installed, under the same rule as any build.
- **Self-update leftovers.** A self-update that is killed while it
  downloads leaves a `.esm-update-*` file next to the binary, and its lock
  file `<binary>.update.lock`, which keeps other self-updates out until it
  is 15 minutes old. On Windows a second self-update fails while the
  `.previous` binary of the first one still runs (it cannot be replaced);
  end that process first.
  An update that is killed in the moment between keeping the old binary
  and moving the new one in place leaves the pending file (see
  [Trust](#trust)) next to a `.previous` that is the binary that is there.
  That mark is stale, and it is removed without a rollback: by the
  service unit's script at the next start, whichever start it is, and,
  where there is no script, by an ESM that finds it 30 seconds after it
  started. Until then the pending file stays; a service that has run for
  days does not look at it again.
- **A forced self-update takes an older release.** With `force` (admins
  only), ESM takes the release that the release list names as the newest
  even when it is older than the running ESM, as long as its signature
  verifies and its signed version is its tag. The signature shows that the
  binaries are those of a real release; which signed release is offered is
  up to whoever serves the release list.
- **Going back to an older release can need an edit of `esm.json`.** ESM
  writes `esm.json`, with every setting, only when it starts without one.
  A file written by a release that has `keep_steam_builds` holds that
  setting; older releases do not know it and refuse a configuration file
  with a setting they do not know. Before going back to one with a forced
  self-update, remove the `keep_steam_builds` line, and an
  `update_check_every` line if you added one (it is not written by
  default; releases before it was added refuse it), and a
  `log_retention_days` line if you added one (it is not written by
  default either). Such a release also does not delete old logs, and it
  neither shows nor sets aside a `console.previous.log`. In the same way, an
  instance with an announcements, problem report or Steam login token set
  has a `secrets.json` that older releases cannot read (the Steam login
  token: every release before it was added): clear its tokens first
  (`esm secret <name> announcements-token --clear`, and the same for
  `problem-report-token` and `steam-login-token`). Nothing of the
  revisions needs an edit: an older release reads every `instance.json`
  this one writes.
- **An older release does not count its changes.** A release from before
  revisions ignores an instance's `revision` file and does not add to it, and
  so does an edit of `instance.json` by hand. After going back to one and
  forward again, an instance it changed has the revision it had, and a client
  that kept a tag from before could name it. A panel that reads after ESM
  was replaced is not caught by this.
- **A revision starts again with a new instance.** An instance that is
  deleted and made again with the same name is at revision 1 again, so a
  client that kept a tag of the old one could name a revision the new
  instance has. A panel that deletes and makes instances reads after it.
- **A change without `If-Match` is not conditional.** The condition is
  opt-in, so a client that does not send it overwrites as before, and the
  command line sends none.
- **Logs are judged by their last change.** Log retention deletes a file
  once its last change is older than `log_retention_days`, so its first
  lines are older by the time the file spans: a chat file one UTC day, the
  server log and the console output one run. A restart does not shorten
  that: the run's file becomes `*.previous.log` with its last change kept,
  so its lines stay until the retention after that last write, that is the
  retention plus the run's length. A server restarted daily keeps no line
  longer than the retention plus a day; set `log_retention_days` to the
  promised days minus the restart interval minus one (88 for 90 days with
  daily restarts; see [Log retention](#log-retention)). An instance that a
  life-cycle operation holds when a sweep comes (a start, a stop, an
  update, a backup) is swept at the next sweep, an hour later, and the live
  log of a server silent for longer than the retention is deleted while
  the server holds it open.
- **The audit log is kept for ever.** It is ESM's record of every change
  and is not covered by log retention. It holds the IP address of every
  client that made a call without a valid login that is recorded (a failed
  login or setup, a refused change, the rate limiter's notes), the names of
  ESM users, and the person a `site` call says it acts for. These are
  callers of ESM's API, not players of the game servers.
- **A stop during a Steam install can take a while.** ESM ends a Steam
  install it is running when it stops, but the copy of the app's files
  into the install work folder only stops between files, so a stop may
  wait until the copy gets there. The stop timeout of the service manager
  applies (`TimeoutStopSec=60` in the unit of `esm service install`).

## Open items

- **Keep game servers away from ESM's files.** Today a game server runs as
  the ESM account, so a compromised server (it faces the internet) can read
  ESM's secrets and act as admin through the socket. Planned: run game
  servers under a separate account, or at least deny them `<root>/secrets`,
  the socket and the other instances' folders (systemd
  `InaccessiblePaths=`), and move the socket out of their reach.

## Open questions

- The UNCONFIRMED items in [The real server](#the-real-server).
- Whether the server can save on request, so backups need not wait for the
  next periodic save.
- When the game server reads its passwords from the secrets file. That is
  what lets the command-line compatibility mode be removed.
- Whether a server that does not confirm its passwords should be refused
  instead of only flagged.
- How Steam branches map to ESM channels (today each source names its
  channel).
- Whether several boxes should be managed from one page, and how.

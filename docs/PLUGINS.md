# Write a plugin for TinyNAS

A plugin is a `.tnp` file with one or more static Linux x86-64 programs and a `plugin.json` file.
Write it in any language that can build a static binary (the sandbox has no shell, libc or other programs to call).

The shortest example is [`plugins/web`](../plugins/web), which has only `plugin.json` and `main.go`.

## Package

A `.tnp` file is a tar compressed with gzip.

- The first file must be `plugin.json`
- Only normal files and folders are allowed, no links. Names may use `A-Z a-z 0-9 . _ + @ -`
- At most 1 GB and 5,000 files in total
- Add `licenses.txt` if it contains other people's code

```bash
tar cf - plugin.json bin licenses.txt | gzip -9 > hello-1.0.0.tnp
```

## plugin.json

```json
{
  "api": 1,
  "id": "hello",
  "name": "Hello",
  "version": "1.0.0",
  "arch": "amd64",
  "license": "MIT",
  "description": "One or two sentences on what it does for the user",
  "exec": ["bin/hello"],
  "memory_mb": 64,
  "network": false,
  "shares": "ro",
  "web": {"port": 8090, "auth": "user", "open": "Open the page"},
  "ports": [],
  "settings": [
    {"key": "greeting", "label": "Greeting", "type": "text", "default": "Hello"}
  ]
}
```

| Field | Meaning |
|---|---|
| `api` | Must be `1` |
| `id` | A permanent name, `a-z 0-9 -`, used to match updates |
| `exec` | The program in the package, followed by its arguments |
| `memory_mb` | Memory limit, 16-8192. Above it the plugin is killed and started again. On machines with little memory a plugin gets at most half of the total |
| `network` | `true` = can connect to the internet and other devices at home. Left out = no network at all |
| `shares` | `"ro"` or `"rw"` = the admin can choose several shares for it. Left out = doesn't ask |
| `web` | The plugin's web page, see below |
| `ports` | Other ports it opens itself, `{"port", "proto": "tcp"/"udp", "vpn"}`. Needs `network`, and ports must be 1024 or higher. The firewall closes ports that aren't declared |
| `docker` | `true` = can control Docker, see [below](#docker-rights) |
| `settings` | Fields on the admin page |
| `i18n` | Translations, see [below](#translations) |

Types of `settings`: `text`, `password`, `number`, `bool`, `select` (with `options`), `time` and `share` (with `mode` set to `ro` or `rw`).
You can add `required`, `default` and `help`. Values of type `password` are never sent back to the browser. `time` is stored in UTC.

Ask only for the rights your plugin uses. The admin sees the list before turning the plugin on, and if a new version asks for more, the plugin stays off until the admin confirms.

## What a plugin sees

| Path | What it is |
|---|---|
| `/app` | The package, read-only. The only place programs can run from |
| `/data` | The plugin's own storage, in the pool. Kept on updates, deleted with the plugin (also `HOME`) |
| `/tmp` | Temporary files, on disk so they don't use memory |
| `/shares/<share name>` | Shares the admin chose |
| `/share/<key>` | The share chosen in a setting of type `share` |
| `/etc/tinynas.json` | The settings, also in `TINYNAS_CONFIG` |
| `/run` | The socket and the status file |

`/etc/tinynas.json` looks like this:

```json
{
  "settings": {"greeting": "Hello"},
  "shares": [{"name": "photos", "path": "/shares/photos", "mode": "ro"}]
}
```

The program runs as the owner of the files users create over SMB (uid/gid 1000 in TinyNAS OS, another number on Linux, so don't hard-code it). It has no capabilities and only sees its own processes.
If a share it was given is deleted, TinyNAS stops the plugin, so a program never sees an empty folder in place of the real share.

## Web page

Serve HTTP on the unix socket at `TINYNAS_SOCKET`. You don't open a port or ask for `network`.
TinyNAS accepts connections on `web.port`, both HTTP and HTTPS, checks access and then passes them on.

| `auth` | Who can open it |
|---|---|
| `none` | Everyone on the local network (and VPN if the admin allows it) |
| `user` | NAS users, with the file page's cookie or HTTP Basic |
| `admin` | An admin who is signed in |

`"public": true` works since 0.12 and only with `none`. The admin then gets a checkbox to open the plugin to the internet through Tailscale Funnel. It is off by default, and only one plugin can be public at a time.
Requests from outside are only `GET` and `HEAD`, without cookies or `Authorization`, and `X-Forwarded-For` holds the visitor's real address. Older TinyNAS versions ignore this field.

Every request has `X-Tinynas-Lang`, the language this person sees, such as `en` or `th` (since 0.14).

Requests that passed the `user` check have extra headers:

- `X-Tinynas-User`: the user name
- `X-Tinynas-Shares`: shares this person can edit, as a URL-encoded JSON array
- `X-Tinynas-Readonly`: shares this person can only view, in the same format (since 0.10). A plugin that doesn't know this header won't see those shares, so it can't let someone write to them by accident

**The plugin must check that the user has access to the share they ask for**, because the plugin sees every share the admin gave it, not only that person's.
These headers can't be faked from outside, and TinyNAS cookies and passwords never reach the plugin.

## Translations

Write everything in English and add other languages under `i18n` in `plugin.json` (since 0.14, older versions ignore it):

```json
"i18n": {
  "th": {
    "Hello": "ทักทาย",
    "Open the page": "เปิดหน้า",
    "Greeting": "คำทักทาย",
    "{0} file(s) sent": "ส่งแล้ว {0} ไฟล์"
  }
}
```

- The key is the exact English text. `{0}`, `{1}` stand for values, and the translation can use them in another order
- TinyNAS translates `name`, `description`, `open`, the `settings` (label, help and options) and the text in the status file. Text without a translation stays in English
- Write `1 file(s)`. English readers see "1 file" and "2 files"
- For the plugin's own page, use `X-Tinynas-Lang`. In Go, [`plugins/host`](../plugins/host/lang.go) has `Translations`, `Lang`, `Tr`, `Reply` and `Page`, so the page and its messages use the same list. [`plugins/backup`](../plugins/backup) is an example

## Docker rights
Available since 0.11. This right equals root access, so it needs `network` and `web.auth` set to `admin`. The admin must enter their password to turn it on, and only one such plugin can run at a time.
`/etc/tinynas.json` then also has `docker`:

```json
{"docker": {"own": true, "data": "/data", "shares": "/shares", "uid": 1000}}
```

| `own` | Where | What the plugin must do |
|---|---|---|
| `true` | TinyNAS OS | It runs as root and PID 1 in a sandbox that can create containers. It must start dockerd itself and keep it away from the firewall (`iptables: false`). TinyNAS does NAT for bridge networks |
| `false` | An existing Linux | It runs in the normal sandbox. The machine's Docker is at `/run/docker.sock`. If the machine has no Docker, the connection fails |

`data` and `shares` are where `/data` and the shares are as dockerd sees them. Use them when mounting folders into containers. See [`plugins/docker`](../plugins/docker) for an example.

## Status

Write a JSON file at `TINYNAS_STATUS` (write a new file and rename it over the old one). The text shows on the admin page.

```json
{"level": "ok", "text": "Last backup 2 hours ago"}
```

A plugin with the `docker` right can add `"ports": ["8096/tcp"]`. TinyNAS opens the firewall for the ports in the list and closes them when they leave it.

`level` is `ok`, `warn` or `error`. `error` also sends a notification to phones, so only use it when the admin has to do something.

## Lifecycle

- When the settings change, the plugin is updated or the NAS shuts down, you get `SIGTERM` and have 10 seconds
- If the program exits or crashes, TinyNAS starts it again and waits longer each time, up to 5 minutes
- stdout and stderr show under "Log" on the admin page. Don't print passwords

The Go package [`plugins/host`](../plugins/host/host.go) has functions for all of this: `Load`, `Serve`, `User`, `Status`, `StatusPorts` and `Stop`.

## What the sandbox can and can't do

Plugins share the kernel with the NAS. The sandbox keeps a buggy or hacked program away from settings, passwords and files outside the shares it was given.
It doesn't protect against holes in the kernel itself, and a plugin that has both shares and network access can send the files in those shares elsewhere.
`io_uring`, `ptrace`, `unshare`, new namespaces, `mount`, `bpf` and sockets other than unix and IP don't work. Normal Go, Rust and C programs don't need them or have a fallback.

`test/probe` is a plugin that tries to break out. The `plug` and `linuxbox` test suites use it.

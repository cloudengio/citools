# [cloudeng.io/citools/pconn](https://pkg.go.dev/cloudeng.io/citools/pconn?tab=doc)


Usage of `pconn`

    manage persistent network connections

           connect - maintain the connections that have port forwards, for one or more groups or for all of them
             serve - open and serve a page listing the configured connections, which starts and stops them on demand
              tmux - attach to a tmux session over a connection, reconnecting and reattaching if it is lost
    screen-sharing - open macOS Screen Sharing over a persistent SSH tunnel (direct or via proxy)
            config - show the configuration, and its documentation.

global flags: [--config=config.yaml --log-file= --log-format=json
--log-level=0 --log-source-code=false --log-tempfile= --verbose=false]

    -config value
      YAML configuration file; if unset, config.yaml in the `pconn` directory
      of the user configuration directories is used. The current directory is
      not searched unless a file is named here (default config.yaml)
    -log-file string
      log file path. If not specified logs are written to stderr, if set to -
      logs are written to stdout
    -log-format string
      log format: text or json (default "json")
    -log-level int
      logging level: 0=error, 1=warn, 2=info, 3=debug
    -log-source-code
      include source code file and line number in logs
    -log-tempfile string
      create a unique log file from this mktemp pattern, eg. myapp-XXXXXX.log,
      in the temporary directory unless the pattern includes a directory, which
      is created if needed. Mutually exclusive with log-file
    -verbose
      enable verbose logging

`pconn` manages a set of persistent network connections (such as SSH) and port
forwards.

It establishes and maintains persistent connections based on a YAML
configuration file, automatically reconnecting dropped connections using
exponential backoff. Each connection has a name and exactly one block of
fields for its type, which the block implies; ssh is the only type. The ssh
block has two optional blocks: port_forward, whose connections can belong
to multiple groups, allowing sets of related connections to be started and
maintained together by the connect command, and tmux, which is used by the
tmux command. A host that cannot be reached from where `pconn` runs is reached
through one that can, which its proxy field names, as ssh's ProxyJump ('ssh
-J') does. The config command shows and documents the configuration.

The serve command opens and serves a page listing every configured
connection, as groups and individually, and starts and stops them as the
page asks: clicking a group brings up its connections and opens a browser
tab for each of their web forwards, so that a connection can be used
without remembering which local port reaches what. The connect command's
--http flag serves the same page, read-only, for the connections it was
told to maintain. The page is embedded in the binary and loads nothing from
anywhere.

The tmux command attaches to a tmux session over one of the configured
connections, running the command line that its tmux block configures, eg.
'tmux -CC new -A -s main' to create or attach to a session using the control
mode supported by iTerm2. If the connection is lost it is reestablished and
the session reattached, which leaves the session itself, and what is running
in it, undisturbed. Logs are written to a temporary file unless a log file
is configured, since anything else written to the terminal would corrupt the
session.

The screen-sharing command opens macOS Screen Sharing (vnc://) over a
persistent SSH forward (direct or via proxy), picking a free local port
automatically unless one is configured.


## External Markdown Files Included Here

### Configuration (config.md)

`pconn` is configured using a YAML configuration file. The configuration defines logging settings and persistent connections. Each connection has a `name` and exactly one block of fields specific to its type, which that block implies. Only `ssh` is supported at present: its `ssh` block says how to reach a host, and has two optional blocks that say what is done over it, `port_forward`, which `pconn connect` maintains, and `tmux`, which `pconn tmux` runs. `pconn config describe` documents the fields, and `pconn config show` shows the configuration that was read, and the file it came from. Unknown fields are an error.

By default the file is `config.yaml` in `pconn`'s own configuration directory: `~/Library/Application Support/pconn` on macOS, `$XDG_CONFIG_HOME/pconn` or `~/.config/pconn` elsewhere. The current directory is deliberately not searched, since `pconn` is run from wherever its connections are wanted and a `config.yaml` there belongs to whatever is being worked on rather than to `pconn`. Use `--config <file>` for a file anywhere else, including one in the current directory.

#### Example Configuration

```yaml
# Where the logs go and what is in them. 'pconn serve' links to the log file
# from the page it serves, and 'pconn tmux' logs to a temporary file of its own
# when none is configured here, since it must not write to the terminal that
# the tmux session has taken over.
logging:
  level: 1 # 0=error, 1=warn, 2=info, 3=debug
  format: text # text or json
  # file: /tmp/pconn.log # the default writes to stderr, and - to stdout
  # temp_file: pconn-XXXXXX.log # a unique file instead; exclusive with file

# Each connection has a name and exactly one block of fields specific to its
# type, which is implied by the block. Only ssh is supported at present. For
# ssh, the port_forward block is used by 'pconn connect', and the tmux block by
# 'pconn tmux <name>'.
connections:
  # A fully specified connection: nothing is left to default.
  - name: dev-web
    type: ssh # optional, since the ssh block implies it
    host: web.dev.example.com
    ssh:
      port: 22
      user: admin
      dial_timeout: 30s
      accept_new_host_keys: true # accept and record host keys not yet known
      port_forward:
        groups: [dev, frontend]
        forwards: [8080:80, 8443:443] # <local>:<remote>
      # tmux is run over the same host, using its own connection.
      tmux:
        forward_agent: true # only for hosts that are trusted
        # The complete command line, run as written by the remote login shell.
        # The login shell does not read .zshrc or .bashrc, so give the full
        # path to tmux if it is only on the PATH set there.
        command: /opt/homebrew/bin/tmux -u -CC new -A -s main

  # host is omitted, so the name is used as the host; it carries the port.
  - name: db.dev.example.com:2222
    ssh:
      user: dba
      dial_timeout: 15s
      known_hosts: [/etc/ssh/ssh_known_hosts]
      port_forward:
        unlimited_retries: false # give up once the retries are exhausted
        groups: [dev, backend]
        # The longer form of a forward: the same <local>:<remote> string, with
        # a url for 'pconn serve' to open. It defaults to
        # http://127.0.0.1:<local>, and none says there is nothing to open, as
        # for a database.
        forwards:
          - forward: 5432:5432
            url: none

  # A minimal connection: port, user and dial_timeout all default.
  - name: shared-cache
    host: redis.internal.example.com
    ssh:
      port_forward:
        groups: [backend, staging]
        forwards: [6379:6379]

  # A connection that only has a tmux block is not maintained by 'pconn connect'.
  - name: build-box
    host: build.example.com
    ssh:
      tmux:
        command: /usr/local/bin/tmux -CC new -A -s main

  # A bastion, which carries the connection below. It is a connection of its
  # own so that the fields saying how to reach it are stated once however many
  # connections are reached through it, and they share one connection to it.
  # Having no port forwards and no tmux of its own, it is maintained for as
  # long as they are rather than being one to connect to in its own right.
  - name: bastion
    host: bastion.example.com
    ssh:
      user: admin
      accept_new_host_keys: true

  # A host that is not reachable from here, so it is reached through the
  # bastion, as ssh's ProxyJump ('ssh -J') does: its forwards run over both
  # connections, and it is verified by its own host key. A proxy may also be
  # given as host, user@host or user@host:port for a host with no connection of
  # its own. Only one hop is supported.
  - name: metrics
    host: metrics.internal
    ssh:
      proxy: bastion
      port_forward:
        groups: [backend]
        forwards:
          # Its web interface is served under a path rather than at the root.
          - forward: 9090:9090
            url: /metrics
          # <local>:<host>:<remote> forwards to a port on a host that
          # metrics.internal reaches but this host does not, for a service
          # with no ssh server of its own to connect to. Where it has one,
          # give it a connection of its own with a proxy instead: the traffic
          # is then encrypted the whole way.
          - 15432:pg.internal:5432
```

#### Configuration Specification

##### Top-Level Fields

- `logging` *(optional)*: Where the logs go and what is in them. It is `cmdutil.LoggingConfig`, so the same fields are available to every command, and each field is overridden by its `--log-*` flag when one is given.
  - `level`: Integer log level (`0` = error, `1` = warn, `2` = info, `3` = debug).
  - `format`: Output format, either `text` or `json`.
  - `file`: Path to write the log to. The default writes to stderr, and `-` writes to stdout.
  - `temp_file`: An mktemp pattern, e.g. `pconn-XXXXXX.log`, from which a unique file is created in the temporary directory, or in the directory the pattern names, which is created if needed. Mutually exclusive with `file`.
  - `source_code`: Include the source file and line of each log call.
- `connections`: List of connection definitions. At least one connection must be specified.

A log file is worth configuring for `pconn serve`, which [links to it](#the-connection-list) from the page it serves, and for `pconn tmux`, which must not write to the terminal that the tmux session has taken over and so logs to a temporary file when neither field is set.

##### Connection Fields

Each entry under `connections` supports the following settings, which are common to all types of connection:

- `name` *(optional)*: A unique identifier for the connection. If omitted, defaults to `user@host:port` (or `host:port` if user is unspecified).
- `type` *(optional)*: The connection type, which is implied by the type specific block that is set, so it can be left out. If it is given it must name that block, and if the block itself is not needed, `type: ssh` alone is enough to select it. `ssh` is the only type at present.
- `host` *(optional)*: The remote host, as a hostname or an IPv4 or IPv6 address, for example `server.example.com`, `192.0.2.1` or `2001:db8::1`. If omitted, `name` is used as the host. For `ssh` it may also carry a user and a port:
  - Host and port: `server.example.com:2222` or `192.0.2.1:2222`
  - User and host: `admin@server.example.com`
  - User, host, and port: `admin@server.example.com:2222`
  - Bracketed IPv6, which is needed to give a port: `[2001:db8::1]:2222` or `admin@[fe80::1]:22`
- `ssh`: The fields for a connection of type `ssh`, see [ssh Fields](#ssh-fields). Exactly one type specific block must be set, so that a connection of another type, added later as a block of its own alongside `ssh`, has no `ssh` block.

##### ssh Fields

The `ssh` block says how to connect to the host, and what is done over it:

- `port` / `ssh_port` *(optional)*: Remote port. Defaults to `22` if not explicitly specified in `host` or `name`.
- `user` *(optional)*: Username to authenticate as. If omitted, defaults to the user in `host`/`name` or the current environment user (`$USER`).
- `dial_timeout` *(optional)*: Duration to wait when establishing the connection (e.g. `10s`, `30s`, `1m`). Defaults to `30s`.
- `accept_new_host_keys` *(optional)*: When true, automatically trusts and records newly encountered SSH host public keys.
- `known_hosts` *(optional)*: List of custom `known_hosts` file paths to consult during SSH host verification.
- `proxy` *(optional)*: Another host to reach this one through, as ssh's `ProxyJump` (`ssh -J`) does, for example a host behind a bastion, see [Proxy Hosts](#proxy-hosts).
- `port_forward` *(optional)*: The port forwards that `pconn connect` maintains, see [ssh port_forward Fields](#ssh-port_forward-fields).
- `tmux` *(optional)*: How `pconn tmux` runs tmux, see [ssh tmux Fields](#ssh-tmux-fields).
- `screen_sharing` *(optional)*: How `pconn screen-sharing` connects to macOS Screen Sharing, as `<local-port>:<remote-port>` or `<local-port>:<host>:<remote-port>`, see [ssh screen_sharing](#ssh-screen_sharing).

`pconn connect` maintains every connection that has a `port_forward` block, and every connection that has none of `port_forward`, `tmux`, or `screen_sharing`, except one that exists only to be proxyed through, see [Proxy Hosts](#proxy-hosts). Connections with only `tmux` or `screen_sharing` are left to `pconn tmux` and `pconn screen-sharing`. Each command makes its own connection, so the blocks of one connection do not share one.

##### ssh port_forward Fields

- `forwards` *(optional)*: The local TCP ports to forward over this connection, each written as one string, typically in flow syntax: `[11001:11000]`, `[8080:80, 8443:443]`. See [Port Forwarding Fields](#port-forwarding-fields).
- `groups` *(optional)*: List of group names that this connection belongs to, typically specified using flow syntax (e.g. `[ci]` or `[dev, frontend]`). A connection may belong to multiple groups simultaneously. Groups only apply to port forwards.
- `unlimited_retries` *(optional)*: Boolean flag specifying whether reconnection attempts should back off and retry indefinitely. If unspecified, inherits the command-line flag setting (default `true`).
- `forward_agent` *(optional)*: As for `tmux`, but `pconn connect` runs no commands on the host, so there is nothing to make the agent available to and it has no practical effect.

##### ssh tmux Fields

- `command` *(required by `pconn tmux`)*: The complete command line to run on the remote host, for example `/opt/homebrew/bin/tmux -u -CC new -A -s main`, which creates the session `main` or attaches to it. It is passed to the user's login shell as written, so it is subject to that shell's quoting, and that shell does not read interactive-only startup files such as `.zshrc`, so give the full path to tmux if it is only on the `PATH` set there. There is no default. The `--command` flag overrides it.
- `forward_agent` *(optional)*: When true, the local ssh agent (`$SSH_AUTH_SOCK`) is made available to tmux and the commands run within it, as `ssh -A` does; sessions started by it then have an `SSH_AUTH_SOCK` of their own. Anyone able to act as you, or as root, on the remote host can use your agent whilst a command runs, so enable it only for hosts that are trusted. Defaults to `false`. If the host refuses forwarding the command is run without it and a warning is logged.

```yaml
connections:
  - name: dev-web
    host: web.dev.example.com
    ssh:
      tmux:
        forward_agent: true
        command: /opt/homebrew/bin/tmux -u -CC -L work new -A -s main
```

##### ssh screen_sharing

`pconn screen-sharing <name>` works for any connection, so `screen_sharing` is only needed to override the defaults (`0:5900`). Setting `screen_sharing: ""` (or `screen_sharing: 0:5900`) opts a connection in with the defaults and marks it as one for screen sharing rather than for `pconn connect` to maintain.

The value uses the same compact `<local-port>:<remote-port>` or `<local-port>:<host>:<remote-port>` syntax as `port_forward` forwards (where `<host>` may be a bracketed IPv6 address), except `<local-port>` may be `0` to choose the first free port from 5901 upwards that no connection is configured to bind. Overridden by `--forward`.

- `<local-port>`: Local port to bind on `127.0.0.1` for the VNC tunnel, or `0` to pick a free port automatically. Give a fixed port for a session that has to keep the same address. A configured non-zero port is one of the connection's local ports, so it must not be one that a forward, or another connection's screen sharing, binds.
- `<host>` *(optional)*: Remote host to forward to from the SSH host; defaults to the SSH host itself (`127.0.0.1`).
- `<remote-port>`: Remote VNC port (typically `5900` for macOS Screen Sharing).

Once the tunnel is up, its `vnc://127.0.0.1:<port>` address is opened with the system's viewer, which on macOS is Screen Sharing; `--open=false` skips that. A viewer that cannot be opened, as on a system with nothing registered for `vnc://`, leaves the tunnel up and prints the address to open it by hand.

##### Proxy Hosts

A host that cannot be reached from where `pconn` runs is reached through one that can, which the `proxy` field of its `ssh` block names, as ssh's `ProxyJump` (`ssh -J`) does. The connection to it is carried by the connection to the proxy host: only the transport changes, so the host is still verified by its own host key under its own name, and its port forwards run over both connections.

`proxy` takes either of two forms:

- **The name of another connection**, for example `proxy: bastion`. That connection says how the proxy host is reached — its user, port, `known_hosts` and so on — so those fields are stated once however many connections are reached through it, and all of them share one connection to it rather than each making its own.
- **A host that has no connection of its own**, given as `host`, `user@host` or `user@host:port`, for example `proxy: admin@bastion.example.com:2222`. It has nowhere of its own to state the rest, so it takes its `dial_timeout`, `known_hosts` and `accept_new_host_keys` from the connection that names it. A value that is a bare word and names no connection is reported as a misspelt connection name rather than taken as a hostname.

A proxy host must itself be reachable directly: one that has a `proxy` of its own is an error rather than the start of a chain, as is a connection that names itself.

The two connections recover together. The connection to the host is carried by the proxy host's connection, so losing that loses this one too, and it is established again once the proxy host has reconnected; a proxy host that cannot be established at all ends the connections through it rather than leaving them retrying through one that will never come back. Both are reported by `pconn connect`, so a connection that is not yet established and a proxy host that is why are distinguishable, and the log line for each connection names the proxy host it goes through.

A connection that has neither `port_forward` nor `tmux` of its own and is used as a proxy host is maintained for as long as the connections reached through it are, rather than being one to connect to in its own right: it is not selected by `pconn connect all` or by group, and naming it says so. A proxy host that does have forwards of its own is maintained in its own right as well, over the same single connection.

##### Port Forwarding Fields

A forward is one string:

```yaml
        forwards: [8080:80, 8443:443, 5432:pg.internal:5432]
```

- `<local>:<remote>` forwards the local port to that port on the remote host, e.g. `8080:80`.
- `<local>:<host>:<remote>` forwards it to a port on a host that the **remote host** reaches rather than to the remote host itself, e.g. `5432:pg.internal:5432`. An IPv6 host is bracketed so that its colons are not read as ports: `1521:[2001:db8::1]:1521`. A middle field of nothing but digits is rejected, since a third port is a mistyped forward rather than a hostname.

That is all a forward needs, including for [`pconn serve`](#the-connection-list), which opens `http://127.0.0.1:<local>` for it. The longer form is the same string with a `url` alongside it, for when that is not what should be opened:

```yaml
        forwards:
          - 8080:80                    # http://127.0.0.1:8080
          - forward: 9090:9090
            url: /metrics              # http://127.0.0.1:9090/metrics
          - forward: 8443:443
            url: https://              # https://127.0.0.1:8443
          - forward: 5432:5432
            url: none                  # nothing to open; the port is still listed
          - forward: 15900:5900
            url: vnc                   # vnc://127.0.0.1:15900 (macOS Screen Sharing)
```

- `forward` *(required)*: The string above.
- `url` *(optional)*: What `pconn serve` opens. A path keeps the scheme and address and replaces the path. A complete URL replaces all of it, taking the local port where it names no port of its own; its scheme must be `http`, `https` or `vnc`, which are the ones the page can link to. `vnc` on its own is shorthand for `vnc://127.0.0.1:<local>`, for macOS Screen Sharing. `none` says there is nothing for a browser to open, as for a database port.

Naming a host in a forward reaches a service that only the remote host can reach and that has no ssh server of its own to connect to, such as a managed database endpoint. Where the host *does* have one, give it a connection of its own with a [proxy](#proxy-hosts) instead: the traffic is then encrypted the whole way rather than only as far as the remote host, and the host is verified by its own key.

#### The Connection List

`pconn serve` serves a page listing every connection in the configuration, as groups and individually, so that a connection can be started and used without reading the configuration file or remembering which local port reaches what.

```
pconn serve                      # opens http://127.0.0.1:8099/, nothing connected yet
pconn serve ci                   # the same, with the ci group already up
pconn serve --http=0.0.0.0:8099
pconn serve --no-browser         # serve it, but open nothing
```

The page is opened in the browser once it is being served, since reaching it is the point of the command; `--no-browser` is for a `pconn serve` that a service runs rather than a person. A browser that cannot be opened is not a failure: the page is still served, and the address is logged.

Clicking a group starts every connection in it; clicking a single connection starts that one.

Each start and stop runs independently of the others, so one group can be started, used or stopped while another is still being started, or is failing to come up. The only requests that are refused are those that would act on a connection that another request is already starting or stopping: a connection that belongs to a group which is being started or stopped cannot be started or stopped on its own until that has finished, and nor can a group while one of its connections is. Stopping a group, or a connection, while it is being started is allowed, and cancels the start; it is how a group that is failing to come up is given up on. Each operation reports on a line of its own, so the reports of operations that run at the same time do not overwrite each other, and the page brings itself up to date in place rather than by reloading, which would end any operation that was in progress. Once they are established — which the page waits for, since a port that is not forwarded yet refuses connections — a browser tab is opened for each of the group's web forwards, at the [`url`](#port-forwarding-fields) of each. A connection that is running can be stopped from the page, which releases its local ports.

The page header links to the log, when `logging` names a file, and says that the logs are going to the terminal when it does not; the log is never opened by itself. The log view follows the end of the file, bringing itself up to date every two seconds, so it shows what happens next rather than only what had happened when it was opened; it shows the last 256KB and links to the plain text of that. Both are served by `pconn` itself rather than being a `file://` link, which a browser will not follow from a page served over http.

The tabs that starting a group opens, one for each of its web forwards, are left in the background and the focus is given back to the list of connections, which is where the next thing is done from. Whether a browser honours that is its own decision rather than the page's, as is whether it allows the tabs at all.

For each connection the page shows who it connects as, the proxy host it is reached through if any, each local port and what answers on it, and its state: `stopped`, `starting`, `connecting`, `reconnecting`, `up`, or `failed` with the reason. Each forwarded port is also a link, so a tab can be opened by hand at any time.

Nothing is opened while a group is being started: its pages are opened, at their own urls, only once its connections are up. They are opened by the page, in the browser the click happened in, which means a browser may ask once to allow pop-ups for the page. One that refuses them changes nothing else: the ports are still forwarded, and the links in the table open the same pages.

The groups and connections a command line names are brought up at startup, as `pconn connect` would, and the rest wait to be started from the page. A connection whose local port is already forwarded by one that is running is refused with the name of the connection that has it, rather than failing once it has been started.

`pconn connect --http=<address>` serves the same page for the connections that command was told to maintain. There it is read-only: that command's set of connections is fixed when it starts, so the page lists them and reports on them but has no controls, and refreshes itself without needing a script.

The page is rendered by `pconn` itself and loads nothing from anywhere — no script, stylesheet or image of its own — so it needs no files alongside the binary and no network beyond this host. It brings itself up to date every five seconds, since what it shows changes as connections are established and lost.

A bare port is served on the loopback interface, because the page names internal hosts and the ports that reach them, and can start connections. An address that names an interface is served on it, which is how to ask for that deliberately. The address is bound before anything is started, so one that cannot be used is reported straight away, and it is refused outright if any connection in the configuration forwards that port: both would bind it here, so one of them would fail and which one would depend on the order they started in. Requests that change the connections are accepted only from the page itself, so that another page in the same browser cannot drive it.

#### Groups and Membership

Connections can belong to multiple logical groups via the `groups` slice of their `ssh` `port_forward` block:

- **Multi-Group Membership**: A connection can serve multiple roles. For example, a database proxy can belong to both `dev` and `backend` groups: `groups: [dev, backend]`.
- **Scanning and Filtering**: When `pconn connect <group>...` is invoked with one or more group names, the configuration is scanned and all connections whose `groups` list contains any of the specified groups are deduplicated, selected, and maintained together.
- **The `all` Group**: Specifying `all` (e.g. `pconn connect all`) selects all connections defined in the configuration file.
- **Single Connection Selection**: If an argument given to `connect` does not match any group name, `pconn` checks if it matches a specific connection `name` and includes that connection.
- **Default Behavior**: If no group is specified (`pconn connect`), all connections defined in the configuration are maintained, provided there are no local port collisions across different groups.

#### Port Conflict Resolution

- **Within a Connection**: A single connection cannot declare multiple forwards binding the same local port.
- **Within a Group**: Multiple connections belonging to the same group cannot bind the same local port. Conflicting configurations are caught during startup validation.
- **Across Disjoint Groups**: Connections belonging to different groups may reuse the same local port (for instance, local port `5432` pointing to a dev database in the `dev` group and to a staging database in the `staging` group). Because only one group is active at a time, no collision occurs.
- If `pconn connect` is run without specifying a group when disjoint groups reuse a local port, `pconn` detects the potential conflict and exits with an error indicating which connections conflict and listing the available groups.



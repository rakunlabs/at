# Running as a systemd service

This runs the AT binary directly on a Linux host, with PostgreSQL in Docker or
installed as a system service.

## Install

Download the Linux archive from the
[releases page](https://github.com/rakunlabs/at/releases), extract it and
install the binary:

```sh
install -m 755 at /usr/local/bin/at
```

Create `/etc/at.yaml`. AT finds it there without further settings:

```yaml
server:
  port: "8080"
  # host: 127.0.0.1                 # only reachable through a local reverse proxy
  # trusted_proxies: ["loopback"]   # when that proxy runs on this machine
  workspace:
    root: /var/lib/at               # task workspaces + persistent assets
store:
  # encryption_key: "change-me"     # encrypts stored credentials
  postgres:
    datasource: "postgres://user:pass@localhost:5432/at?sslmode=disable"
```

Set `workspace.root`. Without it, persistent assets go to `./data/assets`, and
a systemd service starts in `/`.

The file holds secrets, so make it readable by its owner only:

```sh
chmod 600 /etc/at.yaml
```

## Unit file

`/etc/systemd/system/at.service`:

```ini
[Unit]
Description=AT
Wants=network-online.target docker.service
After=network-online.target docker.service
StartLimitIntervalSec=0

[Service]
ExecStart=/usr/local/bin/at
User=root
StateDirectory=at
Restart=always
RestartSec=5

[Install]
WantedBy=multi-user.target
```

```sh
systemctl daemon-reload
systemctl enable --now at
```

`StateDirectory=at` creates `/var/lib/at`. If `workspace.root` is on another
disk, create that directory yourself and add `RequiresMountsFor=/mnt/disk` to
`[Unit]`, so AT does not start before the disk is mounted.

If PostgreSQL is a system service, replace `docker.service` with
`postgresql.service` in both lines.

**User.** [Host terminals](../HOST_TERMINAL.md) need AT to run as root. If you
do not use them, you can set `User=` to a dedicated account. It must be able to
read `/etc/at.yaml` and write to `workspace.root`. Developer Spaces also need
access to Docker, and membership of the `docker` group is equivalent to root.

## Starting after a reboot

AT exits when it cannot reach PostgreSQL at startup and relies on systemd to
start it again. With only `Restart=always`, systemd retries every 100 ms and
gives up after 5 starts within 10 seconds. After a reboot those attempts can be
used up before PostgreSQL is ready, and AT stays down with
`Start request repeated too quickly` in the journal.

The unit above avoids this:

- `After=` starts AT after Docker. Docker being up does not mean PostgreSQL
  already accepts connections, so retries are still needed.
- `RestartSec=5` waits 5 seconds between attempts.
- `StartLimitIntervalSec=0` removes the limit, so systemd never gives up. A
  permanent error, such as an invalid config file, is therefore retried forever
  too. Look in the journal if AT does not come up.

A PostgreSQL container must also start on boot:

```sh
systemctl enable docker
docker update --restart unless-stopped postgres   # your container's name
```

For an existing unit, add the missing settings with `systemctl edit at`.

## Logs and updates

```sh
systemctl status at
journalctl -u at -f
```

To update, install the new binary over the old one and restart. Database
migrations run at startup:

```sh
install -m 755 at /usr/local/bin/at
systemctl restart at
```

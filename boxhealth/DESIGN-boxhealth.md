# boxhealth: the box's own health, read by moteld

moteld reads facts about the host it runs on, each on a timer, keeps
what it found in memory, and serves it at `GET /_motel/health` to a
person with a `health` grant (liveswap/access/DESIGN-access.md;
docs/people.md, "What a health reader reads"). `motel box health`
prints it. The reader writes nothing to the host.

The reader runs inside moteld, as the motel user, under the unit's
sandbox as shipped. No privilege, unit, group or helper was added for
it. It is not part of notify and raises no alert.
`cmd/moteld/health.go` installs it in liveswap
(`liveswap.SetHealthSource`), and liveswap starts it at its app's first
`Start` in the process, so `moteld validate` never reads the host.

## The rows

Each row is `ok`, `look` or `could_not_tell`, with when it was read.
A look carries one command to run on the box; the client prints it and
runs nothing. A could not tell is a read that failed (its error in the
row and in moteld's journal, at Warn), a row not read yet since moteld
started, or a row older than its bound; it is never shown as ok.

| Row | Reads | Look when | Do |
|---|---|---|---|
| `reboot` | `/run/reboot-required` and `.pkgs`; the running kernel's release against `/lib/modules/*/modules.dep` of the same flavour; `/run/systemd/shutdown/scheduled` | the file is there, or a newer kernel of the flavour is installed. A scheduled shutdown is said in either state | `systemctl reboot` |
| `moteld_release` | the release this process runs; `dpkg-query -W -f '${db:Status-Abbrev} ${Version}' moteld` | the two differ, or the package is not `ii` | `systemctl restart moteld`; `dpkg --audit` |
| `clock` | `adjtimex(2)`, no change asked for | the kernel says `TIME_ERROR` or `STA_UNSYNC` | `timedatectl timesync-status` |
| `failed_units` | `ListUnitsFiltered(["failed"])` on the system manager and on the apps' manager (liveswap's connection) | either holds a failed unit; up to five named | `systemctl --failed`, or for the apps' alone `systemctl --user -M motel@ --failed` |

The one program is `/usr/bin/dpkg-query`, by absolute path, with fixed
arguments, `LC_ALL=C` and a 10 s timeout; a read is bounded at a
minute. Files are read through one `fs.FS` at `/`, the bus with
go-systemd, so the tests fake each read.

## Timers and bounds

Each row is first read 30 s after the start, then hourly, and is sent
as could not tell once its read is more than 3 hours old. A request is
given the stored rows; it never starts a read.

## Triage

Findings are triaged by the triage skill on its general scales.
boxhealth's examples:

| Axis | Examples |
|---|---|
| **Severity 5** | a row says ok where the box is not; a row read by someone without a `health` grant; the reader writes to the host, or holds moteld's start |
| **Severity 4** | a read wedges moteld until a restart |
| **Severity 3** | a look the box does not deserve, trusted; a stale row shown as current |
| **Severity 2** | a could not tell where a read could have told |
| **Severity 1** | a journal line's or a row's wording |

### Accepted residuals

None yet.

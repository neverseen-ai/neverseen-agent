# Distribution: installer, services, release, menu bar

## `install.sh`

One POSIX shell script (CI checks it is portable shell). It installs the binaries into
`$PREFIX/bin` (`$NEVERSEEN_PREFIX`, default `~/.local`), writes `~/.neverseen/.env`,
and registers a background service.

```
./install.sh [--shell]     install, start, and optionally wire the shell
./install.sh --status      is it running, and what is it applying
./install.sh --restart     restart it (after editing the config)
./install.sh --logs        follow its log
./install.sh --uninstall   stop it, remove the services, undo the shell line
```

**Where the binary comes from, in order** (`install.sh:22-25`): this checkout when there is a
Go toolchain, an unpacked release archive when the script sits beside one, and otherwise the
latest release, downloaded from GitHub and **checksum-verified** — the third is what somebody
piping this script from the web gets, and it used to be an error message. There is no variable
that switches the verification off: this binary forwards the caller's credentials to a
provider, so an escape hatch on the only integrity check an installation has is the line that
ends up pasted into an internal wiki. Every entry in the archive is read before anything is
written, so one naming an absolute path or stepping out with `..` is refused rather than
unpacked into the home directory the script runs as. The tag is read off the redirect on
`/releases/latest` rather than through the REST API, whose sixty anonymous calls an hour are
spent by somebody else behind a company NAT — a rate limit is not a sentence anybody can act
on; `NEVERSEEN_VERSION` pins one instead, and is the way back to an older release.

**It ends by asking `neverseen status`** rather than treating a registered service as an agent
that is masking, and never fails the installation on the answer: the config it writes chooses
no locale on purpose, so a fresh install is running and recognising almost nothing, which is a
non-zero exit by design. An installer that read that as a failure would report the one thing
that is working as broken.

**Three things it deliberately does not do** (`install.sh:3-20`):

1. **It never exports a base URL into a shell profile.** Agent Veil did, and the day
   somebody stopped the proxy without running its uninstaller, every LLM tool on the machine
   broke with a connection error from a line in a file they had not touched. What goes into
   the profile instead is `eval "$(neverseen env)"`, which prints nothing while the agent is
   stopped — so the tools reach their provider directly, exactly as before it was installed.
   **Availability over enforcement, on purpose**; supervision is what makes it safe, because
   a stopped agent shows up in the dashboard as silent rather than as nothing at all.
2. **It touches no login file unless asked** (`--shell`). Editing a profile is the kind of
   change that has to be requested rather than assumed. `unwire_shell` matches the line
   verbatim, so `SHELL_LINE` has to stay one line and stay recognisable; the rewrite goes
   through a temporary file and a move, so an interrupted uninstall cannot leave a truncated
   login file behind.
3. **It does not enable supervision.** That is the paid half, it needs a backend URL and an
   enrolment token, and it belongs in the config file rather than in an installer's arguments
   where it would land in the shell history.

**The config file ships with the question rather than an answer**: `NEVERSEEN_PII_LOCALE=`
is written empty, because choosing a locale here would be worse than leaving it — scanning
one country's data with another country's patterns masks its invoice numbers and misses its
identifiers. The directory is `0700` and the file `0600`. An existing config is kept.

**`--uninstall` undoes exactly what the installer added and leaves `~/.neverseen/` alone —
but for the session book.** That directory holds the operator's config, the identity a
backend knows the machine by, and any buckets not yet delivered: deleting the identity
silently would have the next install enrol as a **second agent and count twice** against what
they pay for, and deleting the buffer would throw away the record of an outage still in
progress.

The exception is `names.json` and `names.key`, which `neverseen service uninstall` deletes
once the agent has stopped (`proxy.ForgetNames`; both installers reach it through that verb,
so it is decided once). The book holds no value, but with its key beside it a reader can test
whether a given plate or phone number was named, and its week-long bound is enforced by the
running agent's sweep — once the agent is gone, nothing sweeps it. Losing it costs one round
of unexpanded tokens in conversations resumed after a reinstall; nothing is billed twice and
nothing undelivered is lost. What stays after an uninstall is `.env`, `policy.json`,
`control.key`, `agent.json`, the telemetry buffer and `agent.log`.

### One owner of the service definition

`internal/service` renders and registers them; `install.sh` calls it. **One exception, on
the way out**: when `neverseen service uninstall` cannot run — the binary already gone,
or the verb failed — `install.sh` removes the registration itself (`unregister_service`):
unloads and deletes the definitions that verb would have, and the session book. Removing
the binaries over a definition left in place had `KeepAlive` and `Restart=always` respawn
a missing program for the rest of the login. "Reinstall so that you can uninstall" was the
alternative, and nobody wants to read it
(`TestUninstallWithoutTheBinaryStillRemovesTheRegistration`). Before that the
plist and the unit were heredocs in the script, which meant anything else that wanted
to install this agent could only write a fourth copy of them — and of the copies that
drifted, the pair that mattered would be the one that *installed* the agent and the one
that *restarted* it.

```
neverseen service install     register both jobs and start the agent now
neverseen service uninstall   stop and deregister; leaves ~/.neverseen alone but for names.*
neverseen service restart     reload the definition and restart
```

**Three verbs, because each writes or removes a definition** — a restart is an unload
and a load of the same one. `--status` and `--logs` stay in `install.sh`: they observe
and author nothing, so moving them would grow the command without closing any drift.

**It is not a second entrypoint.** It is a subcommand of `cmd/neverseen`; it assembles
no pipeline, holds no secret and reads no environment. What differs between
installations arrives as `--prefix`, which is an argument rather than a variable read
here because `NEVERSEEN_PREFIX` configures an *installation* and not the running agent
— read here, it would owe `.env.example` a line documenting a setting that changes
nothing about what the agent does, and `TestDocumentedEnvironmentMatchesTheCode` fails
in both directions.

**`Render` takes the platform as a field, not `runtime.GOOS`.** That is what lets every
rendering be asserted on every runner: the plist is checked on Linux and the Windows
scheduled task on macOS. A definition only its own platform can test is a definition CI
sees once a release. Only `Apply`, `Uninstall` and `Restart` — which shell out to
`launchctl`, `systemctl` and `schtasks` — are build-tagged.

**The two definitions that already existed are reproduced byte for byte**, verified
against the script's own heredocs before they were deleted. Somebody has these loaded
right now: a plist differing in anything but whitespace is a second definition of the
same job rather than the same one moved. The only bytes that may differ are the ones
that were malformed — paths are XML-escaped now, which the heredocs never did, so a
home directory carrying an ampersand no longer produces a plist launchd silently
refuses.

**One change since, on purpose: no definition names `~/.neverseen/.env`.** The plist
sourced it in a shell (`set -a; . file`) and the unit named it in `EnvironmentFile`, and
both fail outright when the file is absent — `neverseen service install` run without
`install.sh` — which `KeepAlive` and `Restart=always` turned into a respawn loop writing
to `agent.log`. The agent and the icon read the file themselves (`proxy.LoadConfigFile`),
as the Windows task always relied on, so the plists now run the binary directly and the
unit carries no `EnvironmentFile`. Labels and paths are unchanged, so an installed job is
replaced rather than duplicated (`TestNoDefinitionNeedsTheConfigFile`).

**The agent is restarted and the icon is not**, on every platform that registers one:
`KeepAlive` on launchd, `Restart=always` on systemd, `RestartOnFailure` on Task Scheduler,
and none of the three for the icon.
`TestOnlyTheAgentIsRestarted` holds both halves rather than leaving them to the golden
files — a golden file records what the code does, and this records what it must.

That is the *supervisor*. The verb is the other way round: **`neverseen service restart`
restarts the icon too, on macOS and on Windows** — the unload and load of every installed
plist, the `/End` and `/Run` of every registered task. A restart is somebody asking for the
configuration to take effect, and an icon still reporting the old one beside a restarted
agent is the disagreement between two surfaces this package exists to prevent. "Quit the
icon" still holds: nothing brings it back but this verb, asked for by name, or the next
login. Windows spared the icon until the two platforms were aligned; Linux still cannot
restart it, because an XDG autostart entry supervises nothing (`apply_linux.go`).

### Services

- **macOS** — a launchd agent at `~/Library/LaunchAgents/ai.neverseen.agent.plist`, with
  `KeepAlive`, because nobody should stop the masking by accident.
- **macOS, the icon** — a second launchd agent, `ai.neverseen.tray.plist`, deliberately
  **without** `KeepAlive`: the menu offers "Quit the icon", and launchd would put it straight
  back while the person watched nothing happen. Closing a window has to work.
- **Linux** — a systemd user unit at `~/.config/systemd/user/neverseen.service`.
- **Linux, the icon** — an XDG desktop entry at
  `~/.config/autostart/neverseen-tray.desktop`, **not** a second unit. The two jobs go to
  two registries because Linux keeps a background job and a desktop job in two different
  places: a unit would have to be `WantedBy=graphical-session.target`, which only the
  desktops with systemd session integration ever reach, and it would start without
  `DISPLAY`, `WAYLAND_DISPLAY` or `DBUS_SESSION_BUS_ADDRESS` unless the session remembered
  to import them. `~/.config/autostart` is read by GNOME, KDE, XFCE, Cinnamon, MATE and
  LXQt without exception, and what it starts is a child of the graphical session.

  The entry runs `/bin/sh -c "exec … >> ~/.neverseen/agent.log 2>&1"` rather than the
  binary bare, because a desktop entry has no `StandardErrorPath` the way a plist does and
  the icon's one message on this platform is written on the way out. Nothing supervises
  it, for the same reason nothing supervises the launchd one.

  **What changed, and why it was wrong before.** This repository shipped no icon on Linux
  at all, and the reason recorded here for years was that it needs cgo — it does not:
  cgo is darwin's alone, and `GOOS=linux CGO_ENABLED=0 go build ./cmd/neverseen-tray`
  succeeds, `fyne.io/systray` speaking StatusNotifierItem over dbus in pure Go. The real
  reason was the desktop: Plasma hosts a StatusNotifierItem natively, GNOME needs the
  AppIndicator extension, and a job that silently draws nothing reads as an agent that is
  not running. That was a real failure and the wrong remedy — it took the icon away from
  KDE, XFCE, Cinnamon, MATE and every Ubuntu session to spare stock GNOME a message. The
  fix is the message: `internal/tray/sni.go` asks the session bus whether anything owns
  `org.kde.StatusNotifierWatcher`, and when nothing does the binary says which extension
  to install, says the agent is masking regardless, and exits non-zero.

  It asks that one question and deliberately **does not** read
  `IsStatusNotifierHostRegistered` beside it. Some hosts never set that property, so
  requiring it would refuse to draw on a desktop that works — absent where it used to be
  absent *and* absent where it would have shown.

  The message naming the agent as unaffected is the load-bearing half.
  `TestEveryRefusalSaysTheAgentIsUnaffected` holds it: an icon disappearing is exactly
  what it looks like when masking stops, so the one case where it goes for an unrelated
  reason has to say so on its way out.

## Release (`.goreleaser.yml`)

Four build ids, because the icon needs a different build on each platform and the agent
needs one. `neverseen` (`./cmd/neverseen`) builds for darwin and linux, pure Go.
`./cmd/neverseen-tray` builds three times: `neverseen-tray` with `CGO_ENABLED=1` on darwin,
where it links AppKit; `neverseen-tray-linux` with `CGO_ENABLED=0`, where it speaks dbus;
`neverseen-tray-windows` with `CGO_ENABLED=0` and `-H windowsgui`, where it speaks win32.
Three ids rather than one entry with three `goos`, because the cgo flag and the linker
flags differ — and because a broken Cocoa build then costs the icon on macOS rather than
the release of the masking agent. Every archive carries both binaries. CI runs `goreleaser check` and builds
a snapshot on every run, so a broken release configuration fails before a tag does
(`.github/workflows/ci.yml`).

**One workflow publishes** (`.github/workflows/release.yml`), on a `v*` tag and nothing else.
The snapshot in `ci.yml` answers whether the configuration still works; this is the only job
that uploads archives, so the two cannot disagree about what a release is. It runs on macOS
because `neverseen-tray` links Cocoa and needs cgo and frameworks no other runner has — the
agent itself is pure Go and cross-compiles from there. Without it the archives never existed,
and the branch of `install.sh` that unpacks one had nothing to fetch.

**`version` is a `var`, not a `const`** in both `main` packages. Declared `const`, the
`-ldflags "-X main.version=…"` stamp is silently inert and every release reports the same
string — which is what Agent Veil shipped.

## Updates

The agent installs new releases on its own (`internal/update`, wired in
`cmd/neverseen/update.go`). `neverseen update` does the same on demand, and
`NEVERSEEN_AUTO_UPDATE=off` switches the automatic half off. It is on by default because
the workstations this is built for have nobody pushing software to them, and an agent left
on an old release is one whose patterns miss what a newer one masks, with nothing to say so.

**A release is installed on a signature, never on its checksum.** `checksums.txt` is
published beside the archive, so whoever can publish a release can publish a matching
digest: it catches a corrupted download and nothing else. What an agent trusts is
`checksums.txt.sig`, an ed25519 signature over that file, checked against the public keys
compiled into the binary (`internal/update/key.go`). The archive's name carries its version
and is looked up in the signed list, which is what binds the version to the signature.
`TestWhatTheReleaseKeyDidNotSignIsRefused` is the list of what somebody holding the
repository and not the key can publish.

**The key is on the maintainer's machine and in no CI secret** — a release published by
whoever controls the repository or its workflows is exactly what the signature is there to
refuse. So a release takes two steps: the workflow publishes on the tag, then the maintainer
runs `make sign-release TAG=vX.Y.Z KEY=…` and uploads `checksums.txt.sig` to the release.
Between the two, agents see the release and decline it (`ErrUnsigned`, one quiet log line)
and ask again later; **the signature is what rolls a release out**, which also makes it the
moment to try the archives by hand first. `go run ./internal/update/sign/sign.go generate`
makes a key; to replace one, add the new public key, ship a release signed with the old,
and only then drop the old.

**Only a strictly newer release, and only over a release.** Every release ever signed stays
validly signed, so the comparison is the only thing that stops an old one being served
again (`TestAReleaseThatIsNotNewerIsNeverInstalled`). A build whose version is not three
numbers — `dev`, a snapshot, a `git describe` suffix — asks the network nothing
(`TestABuildThatIsNotAReleaseAsksNothing`).

**The new agent is run before it replaces anything** (`neverseen version`, which must print
the release's own version): an agent that does not start is every tool on the workstation
pointed at a port nothing answers on, and the binary that could have fetched the fix is the
one just replaced. Each binary is written under a second name and renamed over the first —
a running executable can be renamed everywhere and safely overwritten nowhere — and the one
it replaced is kept as `neverseen.old`, the way back. The icon is replaced only where one
is installed.

**The agent restarts once no request is in flight** (`watchForUpdate`): it stops, exits
non-zero, and the supervisor starts the new binary — non-zero because the Windows task
restarts on failure only. A restart cuts whatever is streaming, so it waits for an idle
moment, with no deadline. The first check is two minutes after start-up and then every six
hours, so a laptop shut every evening still gets its answer. Nothing in this path can stop
the masking: every failure is a log line and another attempt.

**What it sends**: a `HEAD` on `/releases/latest` and, when there is something newer, three
`GET`s, to GitHub, over https only, redirects included. The `User-Agent` is
`neverseen-updater` — no version, no machine, no identity.

Known ceilings, each a `TODO:` or stated here:

- **`install.sh` and `install.ps1` still verify the checksum only.** The first install has
  no binary to carry a key, and ed25519 is not something portable shell verifies.
- **The icon keeps running the previous binary until the next login**, or until
  `neverseen service restart`: nothing supervises it, by design.
- **On Windows the gap is the task's restart interval, a minute.** launchd and systemd
  restart in seconds.
- **The session mapping does not survive the restart**, as for any restart: the session
  book gives each value its name back, and a conversation resends its history every turn.
- **The key file is the bare seed**, protected by its permissions (`sign.go`).

### The installer is driven by a test, not only by hand

`internal/install` holds nothing but `install_test.go`, and what it tests is a shell
script. Five silent failures were found in `install.sh` by driving it by hand, and
nothing in the tree exercised any of them — against a repository whose rule is that
nothing enters it unexercised.

A Go test rather than a shell harness, because it costs nothing to add: it is in
`make test` and in CI already, `t.TempDir` gives every case a `HOME` and a
`NEVERSEEN_PREFIX` to ruin, and a failure prints like every other failure here. The
script is driven as a subprocess — the real file, not a copy with the awkward parts
removed. `--uninstall` is safe to run in a case because `service_cmd` reaches for a
binary under the temporary prefix, which is not there — so the script falls back to
`unregister_service`, which touches only definitions under the temporary `HOME` and calls
`launchctl` or `systemctl` only when one is there. The case that puts one there puts
stubs for both on `PATH` first: `systemctl --user` addresses the person's own manager
whatever `HOME` says, and would disable the agent of whoever ran the test.

**One seam was added for it**, and only one: `NEVERSEEN_INSTALL_LIB=1` makes the
script define its functions and stop, instead of dispatching a verb. It exists
because the two checks guarding what is unpacked — the digest and the refusal of link
entries — sit behind a download. Pointing `NEVERSEEN_REPO` at a local server does not
reach them and must not be made to: `curl --proto '=https'` refuses `http://` and
`file://`, and that refusal is what makes the checksum worth anything. The archive
checks moved out of `fetch_release` into `refuse_unsafe_archive` for the same reason —
what makes an archive safe to unpack has nothing to do with where it came from.

**Every case was verified by putting the bug back.** A test that passes against the
defect it is named for is worse than no test, and this file proved the point twice
while it was being written: an early draft read the output builders before the
subprocess had run, so eight cases asserted over empty strings and failed for a reason
that had nothing to do with the script. Seven mutations, seven failures, before it was
committed.

The known ceiling is named in the file: the download itself, the launchd and systemd
registration, and the build from source are not reached. `make e2e-claude` and a real
install are what cover those, and a case added here must not reach them either.

## The menu bar binary

`cmd/neverseen-tray` is the **one exception** to the one-entrypoint rule, and its package
doc is where the bar it had to clear is written down.

**It assembles nothing** — no detector, no vault, no provider table, no key, no configuration.
It reads the agent's `/healthz` and paints an icon. There is nothing in it that could come to
disagree with the agent about what masking means, because nothing in it has an opinion about
it.

**What earned it a binary of its own is what happened when it was a subcommand**, which was
tried and measured. The menu bar is Cocoa, cgo is a property of a whole binary rather than of
a subcommand, and `bin/neverseen` came out linking AppKit, no longer building under
`CGO_ENABLED=0`, and running a GUI toolkit's package initialiser in every proxy process that
would never draw anything. Worse, the two then shipped together — a broken Cocoa build would
mean no release of the masking agent at all. That is the rule the telemetry already follows at
runtime, *the thing that watches the control must never be able to stop it*, applied to the
build.

It is also a separate **process** for a reason that has nothing to do with cgo: an icon inside
the proxy vanishes at the exact moment it becomes useful. The state worth showing is that the
agent is **not there**, and only something that outlasts it can show that.

Anything else proposing a second `main` has to clear the same bar: assembles no pipeline,
holds no secret, and pays a cost the agent would otherwise carry.

It takes exactly one argument, `version`. There is nothing to configure — where the agent
listens is the agent's own setting, read from the environment like everywhere else, and a flag
here would be a second answer to it. `tray.Run` must be on the main goroutine: systray owns
the platform event loop, and on macOS that loop must be the main thread.

### What is testable is kept away from the toolkit

Everything in `internal/tray` that decides **what** to show is separate from the toolkit.
`render` and `watch` take no part of `fyne.io/systray` and are covered by tests; the adapter
that touches the toolkit (`systray.go`) builds the menu from what `render` decided and holds
no decision of its own — the provider pool sizing is the one piece of arithmetic left in it.
A menu bar cannot be asserted on in CI, so what can be is kept where a test reaches it — the
alternative is a feature whose behaviour has only ever run on somebody's screen.

**The menu says; it does not configure.** It used to do both, and `plan.go` existed to hold
the decisions that took: the all-or-nothing rule for a family, the arithmetic around locked
members, which slot held which group past the pool, what a row of each choice was titled.
All of it is gone, and so is half of `internal/tray`, because the toolkit was the wrong shape
for the job. `fyne.io/systray` gives titles and ticks — no radio group, no mixed tick, no
room for the sentence that says what a choice costs — so every one of those absences had
been answered by writing the sentence into an entry's own title ("weak — every value found,
words included; masks code too"), and a menu bar of sixty-character rows is a menu nobody
reads. What is configured is configured on
[`/settings`](configuration.md#settings--where-the-configuration-actually-happens), which has
the room this never had; the menu keeps the one thing an icon in the bar can do that nothing
else can, which is to say without being clicked whether the traffic is masked.

- **The icon follows `Status.Level()` and nothing else**, so the picture and the exit code of
  `neverseen status` cannot disagree about the same agent
  (`TestTheIconFollowsWhetherValuesAreReplaced`,
  `TestAPartlyMaskingAgentGetsItsOwnIcon`). **There are three icons**, because a category
  can be switched off: such an agent is masking, so the masking picture would be the green
  light over the values that are not being replaced, and the unmasked one would be a lie
  about the twenty-odd categories that are. The third is the right-hand square **half
  filled** — the mark's own vocabulary again, and half rather than a smaller inner square
  because at sixteen points an inner shape is three pixels with a one-pixel gap.
- **The menu writes nothing.** "Mask everything again" was its last write and is gone: the
  settings page and `neverseen mask --reset` do it. `PUT /policy` replaces rather than
  patches, so the entry had to send the mode, the locales and the secret level with the
  emptied set — three settings the menu no longer drew, kept and compared only for that
  request, and a stale copy of them was a click that reverted what the page had just
  changed. The menu reads, and opens the page.
- `display` is **one value rather than four calls**, so `watch` can tell whether anything
  changed by comparing two of them — and a fifth thing to show cannot be added without the
  comparison being updated with it. `watch` applies only on a change, because a menu bar told
  the same thing every five seconds redraws itself for the life of the session, and on macOS
  every one of those calls crosses into the main thread (`TestWatchAppliesOnlyWhatChanged`).
- `pollEvery` is 5s and `askTimeout` 2s: on the loopback interface the answer takes a
  millisecond or it is not coming, and an icon that took a minute to notice the agent had
  stopped would be worse than no icon — somebody would trust it.
- `lineCount` is fixed at 6 because a menu bar item is built once and its entries updated in
  place; the toolkit has no notion of a list that grows.
- **The day's count is shown in three places, because no single one is drawn everywhere**:
  beside the icon (`display.title`, `systray.SetTitle` — drawn on macOS, a no-op on Windows,
  the host's decision on Linux), in the tooltip, and under the verdict. It comes from
  `GET /today`, behind the control key, which `ask` reads on every poll — never from `/healthz`, which carries no counter (see
  [`/healthz` and the local callers](../architecture/request-path.md#healthz-and-the-local-callers)).
  When the agent did not give one, **nothing** is shown rather than a zero nobody measured
  (`TestTheDaysCountIsShownOnlyWhenTheAgentGaveOne`). **Which families it counts is chosen
  on the settings page and applied by the agent** — `PUT /today`, stored in
  `~/.neverseen/menubar.json` beside the policy — so the menu bar reads one number and
  decides nothing. A day of database identifiers read as a day of exposure. With every
  family unticked the figure is 0, not absent: the agent did give one.
- The providers offered are **only what the agent says it is serving**
  (`TestTheProvidersOfferedAreTheOnesTheAgentServes`). A hard-coded list would go on offering a
  provider a deployment had pointed elsewhere, and an agent that is not answering serves
  nothing. `maxProviderEntries` is 12, and past it the extras are named as a **count rather
  than dropped quietly** — a menu that silently omitted two would have somebody conclude the
  agent does not serve them.

### The icons are generated and committed

`go run ./internal/tray/icons/generate.go`. Committed for the reason
`testdata/heartbeats.json` is: a generated asset a reviewer can look at beats a build step
nobody can, and the alternative is an SVG rasteriser in `go.mod` for four 32×32 pictures.

**Three sets, and the question that splits them is whether the platform recolours what it is
handed.** macOS does — that is what a template image is — so `*.png` is black plus alpha and
the system redraws it for a light or a dark bar. Windows does not, and reads ICO rather than
PNG, so `*.ico` is a mid grey that carries against both themes: a black shape on the Windows 11
taskbar is an icon that is working and invisible, which reads as an agent that is not running.
Linux does not either, and has room for more than grey — `fyne.io/systray` publishes the
decoded pixels as a StatusNotifierItem `IconPixmap` and the panel paints them as they arrive,
`SetTemplateIcon` there discarding the template and keeping the regular icon — so `*-linux.png`
is coloured: green masking, amber with categories in clear, red when nothing is replaced.

**The colour is added to the glyph, never instead of it.** The right square is still outlined,
half filled or filled, because colour is the channel about eight percent of men read
differently. `stateUnmasked` and `stateAbsent` share one red on purpose: both mean the traffic
leaves in clear, which is all a colour seen from across a desk can say, and what separates them
— choose a locale, or start the agent — is carried by the divider the glyph loses.

Every hue sits in the luminance band that clears 3:1 (WCAG 1.4.11, graphical objects) against
white and against Adwaita's dark bar, asserted on the committed bytes by
`TestTheLinuxIconsAreVisibleOnAPanel`. **TODO:** no single flat colour clears that bar against a
panel of middling luminance — a saturated blue — and the Windows grey has the same ceiling. The
upgrade is an outline in the opposite luminance, which needs a second pass around the coverage
rather than over it.

**The state is carried by the mark's own vocabulary rather than by a badge over it**, and a
strike was tried: it is eight pixels of diagonal at the size this is actually seen, and whether
it reads as "off" or as a smudge cannot be settled anywhere but a real menu bar. The four:

| Icon | What it says | How it is drawn |
| --- | --- | --- |
| `masking` | every category the configuration loaded | right-hand square **outlined** — that value is being replaced |
| `partial` | masking, with categories switched off | the outline, **half filled** — some of it is |
| `unmasked` | answering and replacing nothing | right-hand square **filled** — it is not |
| `absent` | no agent answering at all | filled, and **no divider** |

`absent` is the one a coloured dot would have been for. It cannot be coloured on macOS — a
template image keeps only its alpha — so it says the same thing in the vocabulary that is
available: the divider is the agent standing between a value and where it was going, and there
is no agent. It differs from `unmasked` by that stroke alone, which is why `TestTheIcons`
compares all four pairwise. Both leave the traffic in clear; only one of them is fixed from the
settings page.

## Pointing a tool at the agent

**`shellTools` (`internal/proxy/shellenv.go:51`) is the one owner of how a tool is pointed at
this agent.** One entry per provider carrying three facts that would drift apart in three
tables:

| Field | What it is |
| --- | --- |
| `Variable` | the environment variable its SDK reads |
| `CLI` | the command everybody runs against that variable; empty means "no single obvious one", which is not the same as "there is no CLI" |
| `Caveat` | what somebody has to know before trusting the line, where the tool does not simply honour the variable |

`PointAt` (`:101`) builds the line the banner and the menu bar hand over, `CaveatFor` (`:87`)
the warning; `ShellEnv` writes its `export` from the same table (`:142`) rather than through
`PointAt`, because its line is for a login file and `PointAt`'s is for one shell. What all
three share is the table and the caveat — two spellings of the variable would be two chances
to be wrong about how somebody's traffic gets masked.

**Only two providers are in it**, and the reason is the same one that keeps the other six as
comments in `neverseen env`: a guessed variable name is an instruction that does nothing, and
a guessed command name is worse — it fails with "command not found" after somebody has already
pasted it and believed it. Adding one means a **verified** pair, not a plausible one.

Where the CLI is known the line is a **prefixed assignment** (`ANTHROPIC_BASE_URL=… claude`)
rather than an export: it applies to that run and leaves the shell as it was, which is what
"the command to run" means.

**A caveat is carried to every place the line is handed over.** Codex reads `OPENAI_BASE_URL`
but a `model_provider` in `~/.codex/config.toml` — or `--profile` — wins over it, so on an
already-configured machine the line does nothing, silently, and the traffic goes out unmasked.
That failure has **no symptom from the terminal**, which is why it lives in the table rather
than in whichever surface happened to be written last
(`TestTheCaveatTravelsWithTheLine`).

`PointAt` is unconditional, unlike `ShellEnv`, and that is the whole reason it is a separate
function: it is for one shell now, typed or pasted by somebody who can see whether the agent is
running. A line like that in a login file is the Agent Veil failure. Whatever offers it to a
person has to say so at the point of offering.

**`ShellEnv` (`:128`) asks first and writes nothing when the agent is down**
(`TestShellEnvPrintsNothingWhenTheAgentIsDown`), with a 300 ms timeout so a wedged socket
cannot hang a login (`TestShellEnvGivesUpQuicklyOnAHungAgent`). `--force` prints without
checking.

## See also

- [Configuration](configuration.md) — the environment and the commands.
- [Request path](../architecture/request-path.md#healthz-and-the-local-callers) — the
  `/healthz` type every local caller shares.

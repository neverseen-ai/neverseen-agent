# CLAUDE.md

Guidance for Claude Code working in this repository.

Neverseen is an agent installed on each workstation. It proxies the AI tools
people use to a model provider, masking personal data and credentials on the way
out and restoring them on the way back. Module path:
`github.com/neverseen-ai/neverseen-agent`. Licence: FSL-1.1-ALv2.

**How to describe the licence**: "source available today, open source on a
two-year delay". Never write that the current release *is* open source, and never
write the Apache 2.0 grant as a promise or a plan — it is *additional*,
*irrevocable*, and effective on the **second anniversary of each release**. The
full wording, and why each word is load-bearing: `README.md`, `LICENSE.md`.

The paid supervision backend is a **separate, private repository**
(`neverseen-cloud`, checked out as `../neverseen-cloud`). It imports this one;
this one must never import it, and must compile and run with no backend at all.
Read it there when a change touches `pkg/telemetry`; never add it as a dependency.

## Commands

```bash
make build            # bin/neverseen
make test             # go test -race ./...
make test-cover       # + coverage; the CI gate is 80%
make lint             # golangci-lint
make fmt              # gofmt -w . && go mod tidy

make score            # gate per-category accuracy against score-baseline.json
make score-update     # rewrite that floor from the current run — explain the delta
make bench-accuracy   # the per-category accuracy report
make e2e-claude       # real CLI, real provider, through the agent (spends quota)
make e2e-codex        # the same for Codex signed in with ChatGPT

go test ./internal/detector/ -run TestAccuracyCorpus -v   # one suite, verbose
```

## Architecture — the invariants

Each line below is a rule whose absence has already leaked. **The demonstration —
the request that failed, the value that went out in clear — is in the wiki page
named at the head of each block. Read that page before changing anything in the
area**: the reasoning is what stops a tempting simplification being reintroduced,
and it is deliberately not repeated here.

### The request path — `openwiki/architecture/request-path.md`

- **One entrypoint assembles the pipeline**: `cmd/neverseen`. `cmd/neverseen-tray`
  is the one exception — it assembles nothing and holds no secret. A third `main`
  clears the same bar or it does not ship.
- **Fail closed**: a body the agent cannot read is a 415, never a pass-through;
  one over 32 MiB *after decompression* is a 413 (`requestMaxBytes`). gzip and zstd
  are read — zstd because Codex signed in with ChatGPT sends nothing else.
- **A protocol upgrade is refused, never relayed** (501, `forward`): past a 101 the
  frames go both ways unread. Codex asks for a WebSocket first and falls back to HTTPS.
  `TestAProtocolUpgradeIsRefused`.
- **An answer with no `Content-Type` is a stream when its first line is one**
  (`sniffEventStream`). chatgpt.com sends Codex's stream untyped; read as JSON it was
  expanded as flat text, a restored quote broke the event, and Codex retried forever.
  `TestAStreamWithNoContentTypeIsReadAsAStream`.
- **`codex` is the route for Codex signed in with ChatGPT** (`chatgpt.com/backend-api/codex`),
  named for the tool because only its path on that host is served. `make e2e-codex`.
- **Every route refuses a `Host` that is not this agent's** (`guardHost`, 421) — the
  defence against DNS rebinding reading a *restored* answer. Any IP literal passes,
  because a rebind always arrives under a name; `/settings` keeps its stricter guard.
- **Every route refuses a caller of another account on this machine** (`guardAccount`, 403,
  `peer.go`), and **every surface refuses a listener of another account before a byte is
  written** (`agentClient`, the one client `Query`, `SetPolicy`, `QueryToday` and
  `SettingsURL` use). Loopback TCP carries no identity: another account's request fell
  into the owner's `default` session and came back restored, and whoever bound the port
  first received everybody's control key. The kernel names each socket's owner; own
  account and root pass, a loopback socket that cannot be found is refused, and **a socket
  no process holds is never read as root's** — a connection not yet accepted is its
  listener's (`TestAConnectionNotYetAcceptedBelongsToItsListener`). Asked of every
  caller, not loopback alone — an agent bound beyond loopback is also reached through the
  machine's own address (`TestAnotherAccountIsRefusedThroughThisMachinesOwnAddress`). **Linux only**
  (`/proc/net/tcp`) — a `TODO:` names macOS and Windows.
  `TestAnotherAccountIsRefusedOnEveryRoute`, `TestASurfaceSendsNothingToAListenerOfAnotherAccount`.
- **A body is a JSON document, masked value by value**, never as raw bytes
  (`internal/proxy/jsonbody.go`).
- **A decoded body is a `jsonObject`, not a `map[string]any`** — ordered, and a
  duplicated key is not collapsed. Anything reading a decoded body must switch on
  that type: a `type switch` falling into no branch is silent.
- **The outbound body repeats the inbound one's prefix, and the agent must not be
  what breaks it.** Providers bill less and answer faster when a request's prefix
  matches the previous one's, and a conversation replays its whole history every
  turn — so any reordering, re-indentation or reshaping the agent introduces
  *anywhere* in the body forfeits the cached prefix from that point on, for every
  turn that follows. `jsonObject` being ordered is half of what holds this; masking
  a value in place is the other, and the session mapping is the third — the same
  value must get the same stand-in next turn or the prefix breaks where it appears.
  **Measure it on the reply's `usage`, never by comparing two traces**:
  `cache_read_input_tokens` should equal the previous request's `cache_read` plus
  its `cache_creation`, leaving `input_tokens` at the turn's delta. A trace is
  re-indented before it is written (`json.Indent`, `trace.go`) and the client itself
  collapses the block that carried `cache_control` last turn, so a byte comparison
  of two traces reports a break where the provider sees none.
- **A value keeps its name past the mapping's lifetime, and has only one**
  (`vault.Name`, wired as `Pass.Name` by `Server.newPass`). The model reasons with a token
  inside the thinking `signature`, which the agent can neither mask nor restore, so a value
  renamed after the mapping expired leaves the model writing a name nothing expands. The
  name is looked up **and claimed in one step** under the vault's lock — two steps let two
  requests in flight give one value two names. Keyed by an HMAC, never the value; swept a
  week after its session's last request (`namesTTL`), because a session can be one
  request, **but never while a request is between its `Name` and its `Save`** (`claimed`)
  — swept from under it, its next value was minted at 1 again, on a name it held for
  another; dropped by `Forget` with the mapping.
  `TestATokenTheModelRemembersSurvivesAnExpiredMapping`,
  `TestConcurrentClaimsGiveOneValueOneName`, `TestASweepDoesNotTakeASessionFromUnderARequest`.
- **A name the body already carries as text is never minted** (`Pass.Carried`, set by
  `Server.newPass` for both routes through `carriedIn`, which collects a body's tokens
  once rather than searching it per name under the vault's lock; skipped by one loop in
  `Pass.mask`, over the session's numbering or the detector's own). The model writes placeholders in the shape it sees, ahead of the
  numbering, and the history sends them back: minted, one string stands for two
  things and the placeholder is restored as the value.
  `TestAMintedNameIsNeverOneTheBodyAlreadyCarries`.
- **A restart never hands a remembered name to another value, and gives the remembered
  ones back.** Each session numbers on its own (`vault.next`), and its book — numbering
  and names keyed by fingerprint, never a value — is resumed from `~/.neverseen/names.json`,
  with the fingerprint key beside it in `names.key`, never inside. Written from `Save`,
  never from `Name`; written at once by `Forget`, without the names. The numbering
  survives `Forget`. A file that cannot be read or written is a warning: the fallback is
  counting from 1, never refusing to mask. The file records the substitution mode, and a
  process starting in another one drops the names. What a reader of both files can learn
  — what this agent named in the week before it *last ran* — is stated on `vault.Book`. `TestARestartDoesNotHandARememberedNameToAnotherValue`,
  `TestARestartKeepsTheNamesAConversationRemembers`,
  `TestSimulatedConversationsKeepTheirNames`.
- **Both shapes of a masked value are expanded** — bracket token and stand-in —
  in one forward walk, not a replacement per entry.
- **A credential never gets a stand-in** (`Detector.render`); that is what makes
  value-matching expansion safe. `TestFakeMode` asserts both halves.
- **Streaming holds back a tail** of `detector.TailLen`, not `pii.TokenTailLen`
  alone — a stand-in splits across two events exactly as a token does.
- **A tail belongs to the block it was held back from**, and `closeBlock` releases
  it there.
- **`deltaText` enumerates every shape a provider streams text in** — including
  `delta.thinking` and `delta.partial_json`, which carry tool calls.
- **A tool call's arguments are accumulated and expanded whole** (`jsonFragment`,
  `expandedArguments`), released before the stop that completes them and exactly
  once. Fragments that do not make a document fall back to whole-token expansion.
- **An SSE event is a name line and a data line, and holding one means holding
  both** — `rewrite` withholds the name (`takeName`), the synthesised events carry
  their original's name (`argumentsName`, `templateName`), and a held event's blank
  separator goes with it (`held`). A test stream with no names in it cannot exhibit
  the failure, which is why `namedEvents` exists beside `events`.
- **Overlap arbitration, in order**: credential, confidence, longer span, leftmost.
- **The agent holds no API keys.** The caller's credential is forwarded untouched.
- **What `-a` and `-v` reveal never changes what the agent does.** Every textual
  answer is read for its token counts and its tool calls; only a session that
  minted something has its answer rewritten (`streamRehydrator.observe`, and the
  `len(known) > 0` guard in `unmask`).
  `TestAnAnswerToAnEmptySessionIsForwardedVerbatim` and
  `TestAuditPrintsAToolCallWhenNothingWasMasked` are the two halves.
- **The identifiers a client uses to name itself to Anthropic reach Anthropic in
  clear** (`identifiers.go`). The anchor is the **path** `metadata.user_id` in the
  decoded document — never a field name over raw bytes — the **shape** is the
  second guard, and it applies **by value**, on **Anthropic alone**, where Anthropic
  is the host the route resolves to (`identifierHost`) and not the route's code.
  `Pass.Exempt` is per request because what goes in it is read out of the body being
  masked; `Detector.allowed` is the deployment-wide half of the same idea.
- **The environment is read in one place per setting** — `detector.FromEnv`, or
  `internal/proxy/env.go`. **Never read an environment variable in `cmd/`**; a
  command that has to differ passes `proxy.Options`.
- **Two layers, one-way**: `pkg/pii` is the catalogue, `internal/detector` the
  engine. The catalogue knows nothing about the engine.
- **Routes the agent answers itself are reserved** (`reservedRoutes`), so a
  provider cannot take one.

### The operator surfaces — `openwiki/operations/configuration.md`

- **`/test` is a real tool, not a demo.** It renders one text in both substitution
  modes, using the deployment's own detector. Sent JSON, it answers the console's Try it
  screen with the same two runs (`testjson.go`), replacements as **strings, never
  offsets** — Go counts bytes and the page UTF-16 units.
- **`/settings` is where the configuration happens, and the menu bar only says what is
  happening.** The page holds no engine: it draws from `/healthz` and writes through
  `PUT /policy`, like every other surface. **It is the console** — the React application
  in `console/`, built by `make console` into `internal/proxy/console/` and **committed**,
  so `go build` needs no Node; CI rebuilds it and fails on any difference. Both files are
  inlined into one response as data (`TestTheConsoleCannotCloseItsOwnElement`,
  `TestTheSettingsPageCarriesTheConsoleVerbatim`), and a block the agent serves no data
  for is left out, never drawn from a mock. It exists because the toolkit was the wrong
  shape — no radio group, no mixed tick, no room for the sentence that says what a
  choice costs, so every one of those absences had been answered by writing the sentence
  into a menu entry's own title.
- **Each country is served with what it can find** (`Health.LocaleCategories`, from
  `pii.CategoriesInLocale`) — **labels for a reader, never codes to send back**, and
  **names rather than a count**: the lists overlap and a few categories need no country,
  so `fr`, `gb` and `us` name 8, 7 and 7 against 16 in play, and a count is a number a
  reader adds up and is wrong. `TestEachCountryIsServedWithWhatItFinds` fails if the sum
  ever equals what is in play.
- **Every closed set a surface draws is served, never spelled out by the surface** —
  `Groups`, `AvailableLocales`, `HealthGroup.Credentials`, and `Health.Substitutions` /
  `Health.SecretLevels`. A page with a list of its own goes on offering a name a
  rebuilt agent refuses — 422 on a name the page suggested — and stays silent about one
  it gained. `TestTheOfferedNamesAreOnesTheAgentTakes` asks it of the **payload**: asked
  of `SubstitutionModes()` it passed while the page drew literals of its own. The
  *sentence* describing a choice stays with the surface; it is prose, not a fact about
  what exists.
- **The settings page files a family under one of two headings, and the agent says
  which** (`HealthGroup.Credentials`, from `pii.IsCredentialGroup`). **Not `Locked()`**:
  a family can be locked without being credentials — `GroupDeclared` is personal data
  somebody authored on purpose — and a surface splitting on "can I switch it" would file
  it among the API keys. **The credentials heading carries no switch and cannot**:
  `pii.Switchable` refuses them at the detector, and a request naming one is refused
  whole. **They are listed all the same** — a name is not a control, and "is my vendor's
  key covered" has no other answer in this agent; the menu bar's one-line-with-a-count
  rule was right for a menu and is wrong for a page.
- **A locked category is shown by its notation, not its label**
  (`HealthCategory.Notations`, from `Detector.Notations()` — the loaded patterns, never
  the catalogue, because a postcode has one notation per country). The label says what a
  category *is*, a notation what it *looks like*. `CONN_STR` is the case that forced it:
  one entry whose pattern takes **any** URL scheme, so it names the shape
  (`scheme://user:password@…`) and never three example schemes — a list of examples
  reads as a closed list and is wrong in the direction that matters. `TestOnlyTheCredentialFamiliesAreCredentials` pins the split family by family,
  and fails on a family it has never been told about.
- **What decides is kept out of what draws, in the page too**
  (`console/src/agent/decisions.ts`; `decisions.test.ts` under `node --test
  --experimental-strip-types`, in `make test` and in CI). It is `internal/tray`'s split
  one storey up and it is here for the same reason: a browser cannot be asserted on in
  CI any more than a menu bar can. `plan.go` held these rules for the menu, and deleting
  it without this would have moved a hundred tested lines into JavaScript nothing runs.
  **The decisions import types only**, which Node strips — so the test needs no `npm ci`,
  and a runtime import would pull the browser in with it.
- **`/settings` is the one response body carrying the control key**, so it is closed
  twice **before the key is read**: loopback only, hard, whatever `-l` bound; and the
  `Host` must name this machine (`namesThisMachine`), which is the only defence against
  DNS rebinding available to an agent that implements no CORS. Every refusal is asserted
  to carry **no key**, not merely to return 403 — a guard running after the template did
  would answer 403 with the secret in the body. No key on the agent refuses the page
  rather than serving one whose every control fails silently. The `Host` check reads the
  port as well as the name — `SplitHostPort` does not check that a port is one, and
  `localhost:9787@rebound.example.com` split to the name this guard wanted to see. The
  page is served under `default-src 'none' … connect-src 'self'`, whose clauses the test
  asserts **by name**: a policy that lost one would still look like a policy.
- **Neither guard tells one account from another, so the key is in `/settings` only for a
  ticket** — TCP on loopback carries no identity, and another user's
  `curl -H 'Host: localhost'` was handed the key. `POST /settings` mints a ticket **with
  the key**, so opening the page with it proves the caller can read `control.key`; the
  menu bar opens the link and `neverseen console` prints it, both through
  `proxy.SettingsURL`. **Once and for a minute**, because the link crosses a command line
  other accounts can read; the tab keeps the key in `sessionStorage` so a reload works.
  Without a ticket the page is served keyless and says where to open it from.
  `TestSettingsPageWithoutATicketCarriesNoKey`, `TestATicketOpensTheSettingsPageWithTheKeyOnce`.
- **Refusal is the default for every reserved route**
  (`TestEveryRouteRefusesACallerWithoutTheKey`): none hands the key to a caller without
  it, and each one not in `openRoutes` — named with its reason — refuses. A new route
  that is not classified fails there.
- **`-a` prints every value replaced and restored; `-v` writes every exchange to
  `traces/`.** Two independent flags, and `newAuditor` builds an auditor for either.
  Under the installer's service `-a` files every prompt and every tool call in
  `~/.neverseen/agent.log` — the banner says so on every start.
- **`-l` binds beyond loopback and the agent warns rather than refuses.** The guard
  is `proxy.BeyondLoopback`, asked where the agent starts listening and **not on the
  flag** — the environment variable exposes exactly as much. `:9787` counts as
  reachable. This is what `/healthz` and `/test` being unauthenticated costs.
  **`/settings` is deliberately not in that list** and refuses a caller off loopback
  whatever was bound: the trade that lets a page describe the configuration to the
  network does not transfer to one that hands over the ability to switch masking off.
- **A tool call is printed with its arguments in clear** (`auditor.tool`), from
  `expandedArguments` on the streaming path and `reportToolCalls` on the buffered
  one — both halves or neither. Anthropic's shape only. A `TODO:` names the missing
  ceiling.
- **The console carries no other body.** The body-marking apparatus went with them
  rather than being left as a painter nothing calls.
- **A trace is the only thing this agent writes to disk holding a value in clear.**
  Directory 0700, file 0600. The session is sanitised before it reaches a filename.
  One file per exchange, timestamp-first, with a sequence number. Bodies whole.
- **The answer is recorded as it arrived, before a single replacement was expanded**,
  and appended when the body closes — a caller that hangs up files what had arrived.
- **What the exchange cost is four durations, not one total, and tokens rather than
  a price**: masking (the detector alone), `upstream`, `delivering` (dated at the end
  of the body), `unmask` (summed per event on a stream). The line is omitted rather
  than zeroed when the answer named no model.
- **A stream is also written back together, above the events and never instead of
  them** (`reassemble.go`) — one entry per content block, labelled by the start
  event. Derived, so the verbatim half must stay below it. Omitted for a buffered
  answer.
- **Everywhere else: counts and category names, never content.**
- **Three levels, not two.** `Status.Masking` is deliberately not `Answering`;
  `Status.Level` is deliberately not `Masking`. The exit code of `neverseen status`
  follows **Level**.
- **Four icons, because the menu bar has a question the exit code does not.** The icon
  follows Level and then `Answering` over it (`internal/tray/tray.go`): a stopped agent
  reaches `render` as `LevelNone`, wearing the picture of one that is running and
  replacing nothing. Both leave the traffic in clear — which is why they were one
  picture — but one is fixed from the settings page and the other is not, and the icon
  is what somebody looks at before going there. `absentIcon` is `unmaskedIcon` without
  the divider, because the divider is the agent standing between a value and where it
  was going. **Not a strike through the mark**: that was tried and is eight pixels of
  diagonal at the size this is actually seen (`internal/tray/icons/generate.go`).
- **A level counts the effect, `Disabled` records the intent**, and the level counts
  only what the loaded patterns can emit (`disabledInPlay`).
  `TestTheLevelCountsOnlyWhatTheDetectorCanEmit`.
- **`neverseen mask` and the settings page go through `PUT /policy`** — `proxy.SetPolicy`
  is the one writer a command uses, as `proxy.Query` is the one asker.
  Each lists only what the detector can emit (`Detector.Categories`).
- **The menu bar's day count is behind the control key, never on `/healthz`**
  (`GET /today`, `proxy.QueryToday`), which carries no counter because it is
  unauthenticated. It counts what a pass **minted**, not `Pass.Counts()` — the history a
  conversation resends every turn would be counted again each turn. **Once per session,
  not per conversation**: the session is what the client names, and Claude Code names none.
  `TestTodayCountsAValueOncePerSession`. **The figure counts the families the
  settings page leaves ticked, and the agent applies the choice** (`PUT /today`, stored
  in `menubar.json` beside the policy), so the menu bar stays a reader of one number. A
  display choice, never part of `PUT /policy`: every surface resends the policy whole,
  and a field it carried would be lost by the click that forgot it.
  `TestTodayLeavesOutTheFamiliesNotCounted`, `TestPutTodayChoosesWhatTheMenuBarCounts`.
  The same answer carries, for the settings page, **the day's traffic** (`dayTraffic`, kept
  apart from the heartbeat's recorder, which every report empties), **each model's tokens**
  (`modelTokens`, fed by `usageSink` beside the recorder: raw counts, never a cost; listed
  in the order first seen, so a model keeps its colour, and past `maxTokenModels` summed
  under Other, because the model id is the provider's and the set is open) **and how the
  agent runs** (`agentState`: the heartbeat State's exposure fields, the start, the
  extension's last call) — behind the key, because whether `-a` or `-v` is on tells any
  process where to look. `todayMaxBytes` bounds the whole answer, and
  `TestTodayReplyFitsTheQueryBound` fails at half of it: cut short, the menu bar's figure
  no longer parses.
- **The console's rtk screen makes the case for rtk only to a workstation known to lack
  it, and rtk is run only when the screen is opened** (`GET /rtk`, behind the control key;
  `rtk.go`). `GET /today` carries `agent.rtk`, a lookup (`telemetry.RTKPath`) and never a
  run — it is polled. **Three answers the page must not merge** (`rtkScreen`, in
  `decisions.ts`): the agent did not say — no key, a stopped agent — and nothing is
  claimed; no rtk, and the page says what rtk is for and how to install it (`RtkPitch`);
  an rtk, and its days. The rows come through `telemetry.GainAt`, the heartbeat's reader
  on a binary looked up once, so the path the answer names is the path run: the daily
  rows, never the history. **An rtk that gave no reading is a problem and no days**,
  never an empty record; one that answered with no day is `fresh`, not a chart of ninety
  idle ones. The install lines are rtk's README's, spelled in the page — a `TODO:` names
  the drift — and **its licence is said as rtk says it**: the CLI is Apache-2.0, the
  engine is not. Wired in `FromEnv` alone, so a server built by a test reads nothing.
  `TestRTKThatGivesNoReadingIsAProblemNotAnEmptyRecord`,
  `TestTodaySaysWhetherRTKIsInstalledWithoutRunningIt`.
- **The menu bar writes nothing.** Its last write, "Mask everything again", is gone: the
  settings page and `neverseen mask --reset` do it, and an entry that replaced the whole
  state from a menu had to carry three settings it no longer drew, a stale copy of which
  reverted what the page had just changed. It reads `/healthz` and `GET /today`, and opens
  the page.
- **Four things change while the agent runs**: switched-off categories, substitution
  mode, secret level, loaded locales. All behind one atomic pointer in
  `detector.policy`, the locales carrying `patterns` and `fakes` in one `catalogue`
  value, swapped whole. One atomic load per scan, not a lock.
- **The secret level grades one pattern and only one** — `SECRET_GENERIC`, via
  `pii.SecretStrength` and `Detector.strongEnough`.
  `TestPolicySecretLevelGradesOnlyTheCatchAll`. **Classes, not entropy**; **a
  separator is not a character class**; **the default level is weak, and it has to
  be.**
- **Load order cannot decide a secret against a PII category**: `pickFromCluster`
  ranks on `IsSecret` first.
- **`PUT /policy` replaces the whole state and refuses a partial request — in
  `applyPolicy`**, so the stored file is refused the same way. It is **not a
  transaction**: every surface redraws from the reply, never from its own request.
- **A locale selection is stored in registry order** whatever order it arrived in.
- **An unknown locale code is refused, not skipped.**
- **Changing the mode clears the session mappings, and it is the only setting that
  does** — guarded on the mode having *actually* changed.
  `TestPolicyChangingTheModeClearsWhatWasAlreadyMinted` and
  `TestPolicyResendingTheSameModeKeepsTheMapping`.
- **`scan` and the agent assemble the detector through one function**
  (`proxy.DetectorFromEnv`: the environment, then the stored policy).
- **What a surface changed survives the restart, and the file is the state**
  (`~/.neverseen/policy.json`). One applier (`applyPolicy`) serves the route and the
  start-up read; `off` is stored as the **intent**; **it wins over the environment**;
  an unreadable file leaves the environment alone; nothing is written until something
  actually changes, refusals included — `applied` means the value *differed*. A
  surface resends `Health.Off`, never the switches it draws (`SwitchedOffCodes`).
  Serialised by `policyMu`, written through a temporary name.
- **A category can be switched off, and `PUT /policy` is the only way** — the one
  route that changes what the agent does and the only authenticated one
  (`~/.neverseen/control.key`, 0600, custom header). The whole set is replaced, never
  toggled. **A credential is refused by the detector**, not by the menu
  (`pii.Switchable`).

### The browser extension — `openwiki/architecture/browser-extension.md`

- **The extension holds no engine** — no catalogue, no policy, no mappings, no
  detector. It calls `POST /mask` and `POST /unmask`, each after a `POST /prove` at most
  two seconds old.
- **It lives in this repository because the API is a contract.**
  `extension/testdata/contract.json` is replayed by both sides. Regenerate with
  `make contract-update`, never casually.
- **Fail closed on the way out, open on the way back**, and every block raises a
  banner naming the command that fixes it.
- **`/mask` takes a list, and that is not batching** — one pass is what gives a
  value repeated across two fields one identity.
- **Nothing goes to a listener that has not proved it holds the key** (`POST /prove`,
  open): the extension cannot ask the kernel who listens, so it sends a nonce first and
  goes on only on the HMAC, under the key, of that nonce and **the port the agent's socket
  reached — never the `Host`**, which a relay writes. A proof stands two seconds
  (`PROOF_STANDS_MS`), so a streamed answer is not a second round trip per event, and any
  failure drops it. A check then a send: a `TODO:` names native messaging.
  `TestProveIsBoundToThePortTheRequestReached`, and `contract.test.ts` asserts a failed
  proof is sent nothing after it.
- **`/unmask` is stateless: the tail travels with the client**, held back with
  `detector.TailLen`. `final: true` is the protocol's explicit end.
- **One shared auth helper** (`Server.authorised`), constant-time. **`/unmask` is
  loopback only, hard**, whatever `-l` bound, checked before the key is read.
  **No CORS headers on the agent, ever.**
- **Neither route is captured by `-a` or `-v`**, structurally.
- **The key never leaves the service worker**, and never a bare HTTP route.
- **The page's world names no session and cannot be made trustworthy.** `PageAsk`
  carries no session; `bridge.acceptAsk` rebuilds every field by field, never
  spreading and never casting. `namesAWebSession` is the worker's second copy of the
  rule, and the name it must always refuse is `default`. A banner note carries a
  situation from a closed set, never a sentence.
- **A stream event is rewritten structurally, never as raw bytes**, and the calls are
  serialised — two in flight is corruption.
- **A transport that cannot be masked is refused**, not forwarded: `XMLHttpRequest.send`,
  `sendBeacon`, `WebSocket`.
- **`extension/e2e/run.test.mjs` is the only test with nothing stubbed**, and it
  asserts both halves — what the site received and what the page rendered.

### Supervision — `openwiki/architecture/supervision.md`

- **`pkg/telemetry` is public and the backend imports it — never the reverse.**
- **Nothing in a heartbeat is content.** `TestHeartbeatCarriesNoContent` walks the
  type; a new string field fails until it is on the allow list **with a reason**.
- **`State.Masking` and `State.SwitchedOff` are read at every heartbeat**, not cached
  at start-up like the rest of `State`.
- **`State.Addresses` and `State.Hostname` are the two fields that are personal
  data**, and their entries say why. Local addresses only, loopback and link-local
  dropped, stably ordered, capped. The hostname as the OS gives it — never resolved,
  never hashed.
- **Adding a field means updating `testdata/heartbeats.json` in the same commit**,
  and the example must *exercise* it.
- **Nothing in `internal/telemetry` may reach the request path.** No backend means no
  reporter at all, not a reporter that quietly does nothing.
- **Two cadences in `Run`, and they must stay apart**: a ticker closes a bucket every
  interval whatever the backend is doing; a separate timer sends, on the retry ladder.
- **Buckets are queued on disk**, written by rename, in two files — the queue and the
  bucket in progress (`livePathFor`). Closing a bucket **clears the live entry**.
- **Two bounds** (seven days of age, measured from where a bucket *ends*; 2016
  buckets), and **whichever bites, the loss is counted**.
- **A test whose buckets are fixed calendar dates pins the reporter's clock too**
  (`Config.Now`). `TestRunDrainsABacklogWithoutWaitingAnInterval` also asserts
  `dropped == 0`, because the count alone cannot tell a bucket pruned from a bucket
  never sent.
- **The backlog goes 60 buckets per request, oldest first, retried a second apart**,
  on a ladder capped at the interval and reset by one success.
- **`snapshotInterval` (30s) bounds what a hard kill loses.**
- **`NewRecorder` counts the restart**, because a process builds exactly one.
- **The OpenAI cached-token breakdown is deliberately not read.**
- **rtk is read from its daily rows, never its summary, and never its history**
  (`rtkTally`): the summary falls when rtk purges past ninety days, and the history
  is command lines. Spawned from `collect` before the window is dated — never on the
  snapshot or the way out — with a stripped environment, and wired in
  `superviseFromEnv` only. **`State.RTK` is a `*bool`: nil is "not checked", never
  "absent"**, and `true` means rtk *answered*, not that a file called rtk exists.
- **A map keyed on something the agent observes is keyed on a closed vocabulary, and
  the rest is `Other`** (`pkg/telemetry/vocabulary.go`). The recorder re-checks every
  key (`inVocabulary`). Widening a list is a contract change.
- **The agent computes no average** — power-of-two `Histogram`s, and the backend reads
  the median. The same rule as prices.
- **A session is the conversation the mapping is scoped by** (`conversationOf`).
  `SessionIdle` equals `vault.DefaultTTL` and a test holds them together. The identity
  never leaves the recorder.
- **`Tools.Restored` is read off the expansion, not off the mapping**, and on the
  buffered path `reportToolCalls` runs *before* the whole-document pass.
- **`State` says how the agent itself is exposed** — `Console`, `Tracing`, `Exposed`,
  `Rerouted`, `Allowlisted`.
- **`neverseen replay` is read-only**, and the mapping it decides `Restored` against
  is the trace's own (`recoverMapping`).
- **The settings page enrols a running agent, and it is the only thing that gives one a
  reporter after start-up** (`POST /enrol`, behind the control key; `supervision`,
  `internal/proxy/supervision.go`). Two edits of `.env` and a restart had a refused token
  as a line in a log; here it is a sentence in front of whoever holds the token. The
  reporter is stored **only once the trade succeeded**, so a refusal leaves no reporter
  at all. **The token is presented once and dropped** — never stored, never logged — and
  not under the request's context: a tab closed mid-trade would leave a spent token and
  no identity. Where the agent reports is kept in `supervision.json` beside the policy
  file and read **after** the environment, which goes on deciding for an install it
  configured. **What was counted before the enrolment is not reported** (`fresh`). An
  enrolled agent is shown its state and no form: leaving a backend is not a button. The
  form and the state are the console's **Neverseen Cloud** screen, and "counts, never
  content" is checkable there: `GET /report` is the next report as it stands, read with
  `Recorder.Snapshot` and **never `Take`** — a look must not close the window it shows.
  `POST /report` sends what waits (`Reporter.SendNow`); what waits is noted by `Run`, the
  queue's only owner, never read by a surface.
  `TestTheSettingsPageEnrolsARunningAgent`,
  `TestAnEnrolmentElsewhereThanTheConfiguredBackendIsRefused`,
  `TestEnrolFromOutsideTheLoopReportsAtOnce`, `TestTheNextReportIsShownWithoutBeingTaken`,
  `TestStatusSaysWhatWaitsAndSendNowDeliversIt`.

### Distribution — `openwiki/operations/distribution.md`

- **One type answers `/healthz`** (`proxy.Health`) and **one function asks it**
  (`proxy.Query`).
- **One owner of the service definition** (`internal/service`); `install.sh` is a
  caller — but for `unregister_service`, its fallback when the binary is no longer there
  to uninstall itself, which would otherwise leave a respawn loop behind. `neverseen service install|uninstall|restart` is the whole surface —
  **three verbs, because each writes or removes a definition**. `--status` and
  `--logs` stay in the script, because they observe and author nothing. **`Render`
  takes the platform as a field, not `runtime.GOOS`**, so every definition is
  asserted on every platform; only `Apply`, `Uninstall` and `Restart` are
  build-tagged. The existing definitions are reproduced **byte for byte**, but for one deliberate
  change: **no definition names `~/.neverseen/.env`** — the agent reads it itself, and a
  sourced or `EnvironmentFile` path that is absent is a respawn loop
  (`TestNoDefinitionNeedsTheConfigFile`).
- **The agent is restarted and the icon is not, on every platform** — by the
  supervisor. `TestOnlyTheAgentIsRestarted` holds both halves rather than leaving them
  to the golden files, which record what the code does where the test records what it
  must. The *verb* `neverseen service restart` restarts the icon too, on macOS and
  Windows alike; Linux has nothing to restart it through.
- **The menu bar is a separate process on purpose.** An icon inside the proxy
  vanishes at the moment it becomes useful.
- **A background job and a desktop job go to two registries on Linux**: the agent is
  a systemd user unit, the icon an XDG desktop entry under `~/.config/autostart`. A
  unit for the icon would need `graphical-session.target`, which not every desktop
  reaches, and would start without the session's environment — a job that never runs
  and says nothing. The entry redirects to `agent.log` because it has no
  `StandardErrorPath`.
- **The icon refuses to draw into an empty bus, and says which extension is
  missing** (`internal/tray/sni.go`). Linux has no notification area as a platform
  feature; whether a StatusNotifierItem is drawn is the desktop's decision, and stock
  GNOME needs an extension. It asks **only** whether anything owns
  `org.kde.StatusNotifierWatcher` — reading `IsStatusNotifierHostRegistered` beside it
  would refuse the desktops whose hosts never set it. **Every refusal says the agent
  is still masking**: an icon disappearing is what it looks like when masking stops.
  `TestEveryRefusalSaysTheAgentIsUnaffected`.
- **Everything in `internal/tray` that decides what to show is separate from the
  toolkit.** `render` and `watch` touch no part of fyne.io/systray and are tested,
  and `hostAdvice` is the same split for the session bus: `sni_linux.go` asks, `sni.go`
  decides, and only the second has a test.
- **`shellTools` is the one owner of how a tool is pointed at this agent** — the
  variable, the CLI and the caveat together. Only verified pairs go in, and **the
  caveat travels to every place the line is handed over** — the settings page included,
  which draws from `Health.Tools` rather than a copy (`TestHealthServesTheShellTools`).
- **The icons are generated and committed**
  (`go run ./internal/tray/icons/generate.go`), in **three sets split by one question**:
  does the platform recolour what it is handed. macOS does, so its PNG is a black
  template; Windows and Linux do not, so the ICO is a mid grey and the Linux PNG is
  coloured. A black template on a dark panel is an icon working and invisible, which
  reads as an agent that is not running. **Colour is added to the glyph, never instead
  of it**, and every hue clears 3:1 against a light and a dark panel
  (`TestTheLinuxIconsAreVisibleOnAPanel`). A `TODO:` names the ceiling: no flat colour
  clears a panel of middling luminance.
- **The installer never exports a base URL into a shell profile.** It adds
  `eval "$(neverseen env)"` — availability over enforcement, on purpose. It touches
  no login file unless asked (`--shell`), and `--uninstall` leaves `~/.neverseen/`
  alone **but for the session book** (`names.json`, `names.key`), which
  `neverseen service uninstall` deletes (`proxy.ForgetNames`): the rest is state worth more
  than the agent — the configuration, the identity a backend bills by, an undelivered
  outage — and the book is only a record of values nothing sweeps once the agent is gone.
- **A release is installed on a signature, never on its checksum** (`internal/update`).
  `checksums.txt` is published beside the archive, so whoever can publish a release
  publishes a matching digest; the agent trusts `checksums.txt.sig`, ed25519 over that
  file, against the keys compiled in (`key.go`). **The private key is on the maintainer's
  machine and in no CI secret** — never move the signing into `release.yml`: a release
  from whoever holds the repository is what the signature refuses. A release rolls out
  when `make sign-release` and an upload follow the tag, not before (`ErrUnsigned`).
  `TestWhatTheReleaseKeyDidNotSignIsRefused`.
- **Only a strictly newer release, over a release build**: every signed release stays
  signed, so the comparison is all that stops an old one being served again, and a `dev`
  or snapshot build asks the network nothing.
  `TestAReleaseThatIsNotNewerIsNeverInstalled`, `TestABuildThatIsNotAReleaseAsksNothing`.
- **The new agent is run before it replaces anything, and replaced by rename** — the
  previous one kept as `neverseen.old`. The agent then restarts **once no request is in
  flight** (`watchForUpdate`), by exiting non-zero for its supervisor: Windows restarts
  on failure only. Nothing on this path may stop the masking, and the request it makes
  names no machine and no version. `TestABinaryThatDoesNotRunIsNotInstalled`,
  `TestAnInstalledReleaseWaitsForRequestsInFlight`.

## Conventions

- Conventional Commits (`feat:`, `fix:`, `docs:`, `test:`, `refactor:`).
- **Everything written down is in English** — comments, commit messages, and every
  documentation file wherever it lives (`openwiki/`, `docs/`, a README, a note
  beside the code). A conversation may happen in another language; what lands in
  the tree does not. Two languages in one tree means a reader who can follow half
  of it, and a page nobody updates because it is not in the language the commit
  was thought in.
- **British spelling** in comments and prose — the linter is configured for it.
- Comments say *why*, and name the failure a rule prevents. A comment that
  restates the code is noise.
- Mark a deliberate simplification with a `TODO:` naming the known ceiling and
  the upgrade path.

### Adding a category, a locale, a provider, a contract field

The full procedure, and which test fails on each forgotten step:
`openwiki/workflows/extending-the-catalogue.md`. The rules that survive without it:

- **A PII category** needs its `categoryRegistry` entry (prefix, score, checksum,
  credential flag, **group and label**), its pattern, a line in `pkg/pii/sample.go`,
  a corpus case **including one that must come out untouched**, then
  `make score-update`. `validateCatalogue` panics at package initialisation on an
  unregistered category, a missing group or label, or a duplicate label.
- **A locale** needs a `localeRegistry` entry, `patterns_<code>.go`, a corpus suite,
  a block in `.env.example`, `make score-update`. `Priority` is load order, and load
  order decides which country claims a value both could read.
- **The sample is a reference and must stay one** — every category its set detects
  **and every notation each pattern accepts**, updated in the same commit. Its tables
  are deliberately not derived from the detector.
- **A setting** is one constant in the package that owns it, plus `.env.example`.
  `TestDocumentedEnvironmentMatchesTheCode` fails in both directions.
- **Recall alone cannot fail a pattern**: the `negatives` floor in
  `score-baseline.json` is the other half of the gate
  (`openwiki/workflows/testing-and-accuracy.md`).

### Patterns

**The catalogue, the locales, the substitution modes, and the reasoning behind every
individual pattern are in `openwiki/architecture/detection-engine.md`. Read it before
touching `pkg/pii` or `internal/detector` — every rule there was paid for by a leak
or a false positive, and none of it is reproduced here.**

What follows is only what you would otherwise get wrong on the first attempt, before
you had a reason to open that page:

- **RE2 has no lookbehind and no backreference.** A pattern that must reject a
  preceding character consumes it and points `Group` at the value. Separators that
  have to agree need one alternative per separator, not a character class.
- **Horizontal whitespace only** (`[ \t]`, never `\s`) in any span that could run
  long — with `\s` a span swallows the next line.
- **Go's `\b` is ASCII.** It finds a boundary inside an accented run. Use a leading
  character class and `Group` instead.
- **Beware `(?i)` over a long repetition**, and over a prefix: vendors issue their
  prefixes in one case only.
- **A prefix pattern is free only while Go can scan for its leading literal**, and a
  leading `\b`, a `(?i)`, or an alternation of prefixes each destroys that —
  measured at 62ms against 0.56ms over `docs/testCorpus.txt`. **Two patterns of one
  category is the shape to reach for**, and `Label` is what makes a report say which
  fired. Every alternation of prefixes in the second tier is split.
- **A trailing group that consumes a character makes the span eat the sentence.**
  Close on a permissive body one shorter, then a final class excluding
  `noSentenceTail`.
- **A checksum on its own is not evidence of a category — the length is the other
  half.** Luhn clears ~10% of arbitrary runs, NHS mod-11 ~9%, ABA ~4%, the NIR key
  ~0.9%. Wherever the real identifier fixes a length, the shape must fix it too
  (`ibanLengths`, and one length per card brand).
  `TestCreditCardShapeRejectsLengthsNoVisaHas` uses values that all pass Luhn, so it
  tests the shape rather than the checksum, and refuses to run on a case that does not.
- **`CategoryInfo.Verify` is where a checksum goes** — a value that fails it is
  dropped outright rather than scored down — **and it is for any rule the regex
  cannot express** (`DOBCheck`, `PostcodeCheck`, `GenericSecretCheck`). A `Verify`
  hangs off the *category*, so it guards every notation at once; `Pattern.Verify`
  is the per-pattern half, and the difference matters (`UnclosedBracketCheck`).
- **A `Verify` that reads the clock takes an injectable one.** `DOBCheck` calls
  `dobCheckAt(value, time.Now())` and the suite pins the day; against `time.Now` the
  boundary cases age out one by one and the suite goes green over a rule it has
  stopped exercising. For the same reason a corpus negative uses a year far out.
- **Narrowing a credential pattern is the change that leaks**, so what must still be
  caught is asserted beside what must not:
  `TestGenericSecretCheckRejectsSourceCode` and
  `TestGenericSecretCheckKeepsCredentials` are one pair, neither meaningful alone.
  `TestGenericSecretCheckOverMasksLowercaseMemberAccess` records what was knowingly
  given up, and `TestOurOwnSourceGrowsNoCredentials` is the measure that matters —
  what a code review through this agent would see.
- **A payload that carries the catalogue grows with the catalogue**, and `Query`
  reads `/healthz` under a bound. `TestHealthPayloadFitsTheQueryBound` fails at
  *half* that bound, so the batch that would break it is the one that still gets to
  choose the number.

## Lessons not to reimport

- **Nothing enters the tree unexercised.** A feature that has never run is not a
  feature.
- **No documentation ahead of the code** —
  `TestDocumentedEnvironmentMatchesTheCode` fails in both directions.
- **CI must trigger on the real default branch.**
- **`version` is a `var`, not a `const`** — declared `const`, the `-ldflags` stamp is
  silently inert and every release reports the same string.
- **Never cut a release with work still uncommitted. Refuse, and say what is
  pending.** A tag names a commit, so the working tree is invisible to it: whatever
  is uncommitted is simply not in the release, and nothing about the release says so.
  The trap is not that something is missing — it is that **what was verified is not
  what shipped**. Every gate runs against the working tree: `make test`, `make lint`,
  `make score`, a `goreleaser release --snapshot`. Green means the tree is sound. The
  release is built from the commit, and if the two differ, that green describes code
  nobody published. The person who asked for the release believes their work is in it,
  because they watched the checks pass over it. Check `git status` before the tag,
  never after.

## OpenWiki

Documentation lives in `openwiki/`. **Start with
[the quickstart](openwiki/quickstart.md), then follow its links to the page for the
area you are changing** — the pages named at the head of each block above are where
the reasoning lives, and this file is only the index of the rules.

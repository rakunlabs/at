import type { DocsSearchable } from '@/lib/helper/docs-nav';

/** A guide as the UI renders it — built-in (read-only) or user-authored. */
export interface DisplayGuide extends DocsSearchable {
  id: string;
  title: string;
  description: string;
  iconName: string;
  content: string;
  builtin: boolean;
  /** Search index — mirrors `content`; see DocsSearchable. */
  body: string;
}

function builtin(
  id: string,
  title: string,
  description: string,
  iconName: string,
  content: string,
): DisplayGuide {
  return { id, title, description, iconName, content, builtin: true, body: content };
}

/** Built-in guides ship with the app and cannot be edited or deleted. */
export const builtinGuides: DisplayGuide[] = [
  builtin('reverse-proxy', 'Reverse proxy and client IP', 'Let AT see the real address of visitors behind a proxy', 'Network', `
## Why it matters

AT records the address of every sign-in and limits sign-in attempts per address. Behind a reverse proxy (Turna, nginx, Traefik, an ingress) every request comes from the proxy, so without this setting **all visitors share one address and one sign-in limit**.

## Setting it

This is set in the server configuration, not in the UI, and needs a restart. It decides whose word AT takes for a visitor's address, so only the person who runs the server should change it.

\`\`\`yaml
# at.yaml
server:
  trusted_proxies: ["private"]
  # trusted_proxy_header: X-Forwarded-For   # default; also X-Real-IP or Forwarded
\`\`\`

| Where the proxy runs | Value |
|---|---|
| Same machine, connecting through 127.0.0.1 | \`["loopback"]\` |
| Docker, Kubernetes or an internal network | \`["private"]\` |
| A known address | \`["10.0.0.5"]\` or \`["10.0.0.0/24"]\` |

- \`private\` does not include \`loopback\`. Use \`["loopback", "private"]\` when both apply.
- List only proxies you run. The proxy must add the address it sees to \`X-Forwarded-For\`, or replace the header with it. If it passes the visitor's own header through unchanged, visitors can fake their address.
- Without a proxy, leave the setting out.

nginx: \`proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;\`

## Checking it

Restart AT, sign in, then open **Settings → Users**, expand your account and open **Sign-in history**. The newest entry must show your own address, not the proxy's.
`),
  builtin('email', 'Sending email', 'Email servers for agents, workflows and security notices', 'Mail', `
## Two places

| | Used for | Where |
|---|---|---|
| **Email servers** | Agents and workflows. Add as many as you need; each belongs to a workspace. | Settings → Node configurations |
| **Security notices** | New sign-ins, password and authenticator changes. One per installation. | Settings → Email |

Both support an SMTP server or [Nightmail](https://github.com/anomalyco/nightmail). Only administrators can configure them. Use the send icon next to a server to send a test email.

## From an agent or Chats

1. Edit the email server and turn on **Agents may send**.
2. Fill in **Allowed recipients**, for example \`@example.com\`. With an empty list agents can write to anyone, and a web page or file an agent reads could trick it into sending data out.
3. Enable the \`send_email\` tool on the agent, or in the Chats workbench. In Sessions and channels you can also add it to the agent's confirmation-required tools, so a person approves every email.
4. If the tool answers *execution authority denied*, allow \`send_email\` for the workspace under **Settings → Execution**.

With several servers, tell the agent which one to use by name.

Attachments, up to 20 files and 25 MB in total:

| Source | Meaning |
|---|---|
| \`report.pdf\` | A file the agent made in its work directory |
| \`files:reports/june.pdf\` | A file from the Files page |
| \`media:<id>\` | An image or file made in the conversation |

Each server accepts 60 emails from agents at once, then one per minute.

## From a workflow

Add an **Email** step and choose the server. Recipients, subject and body are templates. Attach files with the *Attachments* field or by connecting a step that produces a file to the \`attachments\` port. A workflow can use every email server of its workspace, whether or not agents may.
`),
  builtin('workflows', 'Workflows: versions, loops and runs', 'Publishing, loops with collected results, and what to check when a run fails', 'Workflow', `
## Saving and publishing

- **Save** stores your work as a new version. **Publish** makes the latest version live.
- Schedules, webhooks, agent tools and Workflow Call run the **live** version. The editor and \`POST /api/v1/workflows/run/{id}\` run the latest saved one; add \`?version=N\` to choose.
- The first saved version goes live by itself.

## Loops

1. Add a **Loop** and give it a list, for example \`data.items\`. The steps after it run once per item, 10 at a time by default.
2. End the loop with **Collect**. Everything after it runs once, with all results in the order of the list.

If one item may fail without stopping the rest, set **When an item fails** to *Continue with the other items*. Failed items appear on Collect's \`errors\` output.

## Settings

| Setting | Use it when |
|---|---|
| Run independent steps at the same time | Branches do not depend on each other and you want a faster run |
| Survive restarts | A run takes long or must not be lost when the server restarts |
| Time limit | A run must not hang |

With *Survive restarts*, a webhook's \`body\` is plain text; use \`body_json\` for parsed JSON.

## When a run fails

Open **Runs → History → Details**. You see each step, its duration and error. *Show on canvas* puts the step outputs on the canvas, and *Run again* opens the run panel with the same inputs.

Inputs and outputs are kept for 7 days, and only while request bodies are captured for traces. Passwords, tokens and API keys are replaced with \`***\`.

## Schedules

If a scheduled run is still going at the next time, that time is skipped and noted in the run's log. You can allow overlap on the schedule.
`),
  builtin('free-tiers', 'Personal free-tier setup', 'Connect your own accounts without pooling other users’ credentials', 'KeyRound', `
## Connect your own free-tier accounts

Open **Providers → Free-tier setup and workspace policy**. AT supplies setup documentation, not tokens or an entitlement to a provider's free plan.

1. Select official API providers and create your own accounts using the registration links.
2. Paste each key, choose the models eligible under your plan and copy limits from your account console. Model hints are suggestions, not a promise of eligibility.
3. Set optional daily/monthly request and token ceilings. A provider-wide pool is shared across models; model-specific limits are additional ceilings. Never count the same upstream pool once per model.
4. Confirm data-use and billing terms. Some free plans permit training on submitted content or are evaluation-only. No shared-use or resale permission is implied.
5. Create the providers and a personal priority profile. An optional **existing paid fallback** is always last and may incur charges. With no fallback, exhaustion returns an error rather than deliberately choosing a paid model.
6. If permitted, create a model-restricted personal gateway token (30-day expiry). Copy it once. Shared workspace tokens cannot reach your private profile.

### How quota enforcement works

Counters and reservations are stored in PostgreSQL by physical provider ID, shared across users and replicas. Windows reset at UTC midnight and the first of each month. AT reserves estimated input plus the requested output allowance (32,000 output tokens when omitted), then settles reported usage. No output cap is injected. Use an explicit output allowance for small token quotas. Missing usage retains the estimate; failed upstream attempts still count as requests. A crash leaves its reservation charged conservatively until rollover. Opaque calls cannot use token quotas without an estimate: use request ceilings for those calls.

Quota exhaustion returns 429 with code provider_quota_exceeded and Retry-After, and advances a configured fallback chain without another upstream call. The local ceilings do not include activity outside AT, do not reconcile multiple AT provider rows using the same upstream account, and do not guarantee zero charges. Disable upstream automatic top-up or paid usage where the provider supports it.

### Workspace control

Workspace administrators may block catalog free-tier personal providers and known catalog endpoint hosts. This conservatively blocks paid accounts on those hosts too. An optional exact-host HTTPS allowlist covers all personal endpoints (an empty list permits none); proxies and TLS opt-out are refused with that list. Policy is checked on create/update, catalog reads and live server-side provider resolution. Other workspaces keep their own policy. These are provider controls, not a network sandbox: trusted-host tools, browser-local providers and external relays require separate controls.

### Partial setup and maintenance

Setup is not one database transaction: successful providers are retained if a later step fails. The page names saved references and never retries writes automatically. **Continue setup** checks stable provider keys and reuses completed steps. You can correct a profile name conflict without creating duplicate providers. If a token response was lost, use API Tokens to rotate that token instead of creating another blindly. Edit a provider's daily/monthly quota section to see usage and configure additional model pools.

Personal profiles are workspace-bound and private to their account. They appear in that account's personal-token gateway model catalog; their names are unique in the workspace. The ordinary Routing profiles page shows your profiles when you have its management permission. No one else's key is borrowed on exhaustion.

### Existing aggregators

A self-hosted FreeLLMAPI or OmniRoute can be added as a custom OpenAI-compatible personal provider, using its own base URL and unified key. That is optional, not required by this setup. AT sees aggregate usage for that endpoint, not its underlying account balances. In Chats a browser-local provider can instead reach an aggregator on your computer; server-side workspace quotas do not apply to browser-local calls.
`),
  builtin(
    'developer-computers',
    'Your computer as a Developer Space',
    'Connect a laptop, home PC or server with `at machine connect` and work on it from Chats',
    'Terminal',
    `
## Your computer as a Developer Space

A Developer Space normally runs in a Docker container on the AT server. If the server has no Docker, or you want the agents to work on **your own machine** (your laptop, a home PC, a build server), connect that computer instead. The space then becomes a folder on it: the file tree, terminal, source control and the Chats **Developer Space** tools all run there.

The computer opens an **outbound** connection to AT. You do not open a port, set up a VPN or change a firewall, and the AT server needs no extra configuration.

### What you need

- The \`at\` binary on the computer (the same program as the server; a download command is shown below). Nothing else: no Python, Docker or extra tools. File browsing, editing, previews and downloads are handled by \`at\` itself.
- Linux, macOS or Windows. On Windows, \`dev_bash\` needs a \`sh\`; install **Git for Windows**. The terminal uses ConPTY (Windows 10 1809 or later).
- The computer must be able to reach AT's address over HTTPS.

### 1. Add the computer in AT

1. Open **Developer Spaces**, open the space menu in the toolbar and choose **Computers…**.
2. Enter a name (for example *Home PC*) and choose **Add computer**.
3. AT shows a pairing command with a **one-time token**. It works once and expires after **15 minutes**; **Pair again** creates a new one.

### 2. Run the command on the computer

If \`at\` is already installed:

\`\`\`bash
at machine connect --server https://at.example.com --token atpair_…
\`\`\`

Linux / macOS, downloading \`at\` from the latest release first:

\`\`\`bash
os=$(uname -s); arch=$(uname -m); [ "$arch" = aarch64 ] && arch=arm64
curl -fsSL "https://github.com/rakunlabs/at/releases/latest/download/at_\${os}_\${arch}.tar.gz" | tar -xz at
./at machine connect --server https://at.example.com --token atpair_…
\`\`\`

Windows (PowerShell, \`at.exe\` from the release zip):

\`\`\`powershell
.\\at.exe machine connect --server https://at.example.com --token atpair_…
\`\`\`

Copy the command from the Computers panel rather than typing it: the server address there already includes AT's sub-path, if it has one.

The first run trades the token for a credential and saves it in your config folder (\`~/.config/at/machine.json\` on Linux, readable only by you). The computer turns **online** in the Computers panel within a few seconds.

By default the folder \`~/at-workspace\` is shared and created if missing. To share another one:

\`\`\`bash
at machine connect --root ~/code
\`\`\`

Keep the command running; **Ctrl+C** disconnects. Later runs need only \`at machine connect\`; the server, credential and folder are remembered.

#### Self-signed certificates

If the server uses a certificate your computer does not trust (a self-signed or internal CA certificate on a test installation), pairing fails with an error such as \`x509: certificate signed by unknown authority\`. To skip certificate verification, add \`--insecure-skip-verify\`:

\`\`\`bash
at machine connect --server https://at.example.com --token atpair_… --insecure-skip-verify
\`\`\`

The setting is saved with the credential, so later runs keep it. Every start prints a warning while it is on. To turn it off again:

\`\`\`bash
at machine connect --insecure-skip-verify=false
\`\`\`

Use this only for testing. Without verification, anyone who can intercept the connection can take the computer's credential and run commands in the shared folder. The better fix is to trust the server's CA on this computer: add it to the system certificate store, or on Linux point \`SSL_CERT_FILE\` at the CA file.

### 3. Create a space on it

Once the computer shows **online** under **Computers…**, press **Create space** on its row (or **Open space** if it already has one). Or create it from the space menu:

1. In the space menu choose **New space**.
2. Pick **One of my computers**, choose the computer, and optionally a **Folder** inside the shared folder (for example \`code\`; empty means the whole shared folder).
3. Choose **Create**, then **Open**.

Each top-level folder in the space is a project, exactly as in a container space. You can keep several spaces, on containers and on computers; the one marked default is used by Chats unless a chat picks another.

### 4. Use it from Chats

Turn on the **Developer Space** tools in the Chats workbench and pick the space. The agent reads and edits files, runs commands and commits **on your computer**. The **Work on <project> in Chats** link in Developer Spaces opens a chat with the tools already on.

### Security: commands run as you

- Commands run as **the account that started \`at machine connect\`**, with its files, SSH keys and network access. There is no container around them. Do not run it as root or Administrator.
- Paths are confined to the shared folder: AT refuses anything outside it. Commands you or the agent run can still reach whatever that account can.
- Keep the approval mode in Chats on **ask** or **auto** unless you trust the task: \`ask\` asks before every command, \`auto\` asks before risky ones (push, \`sudo\`, \`rm\` outside the project, …). **allow all** never asks.
- Removing or resetting a space on a computer **never deletes files there**; only the AT record goes away.

### Managing computers

\`\`\`bash
at machine status    # which server, name and shared folder are saved
at machine forget    # delete the saved credential from this computer
\`\`\`

Under **Computers…**, click a name to rename it, **Pair again** after reinstalling, and the bin icon to remove it. Removing a computer closes its connection at once and its credential stops working; its spaces stay listed (offline) until you delete them.

To keep it connected after logout or reboot, run \`at machine connect\` from your system's service manager (a systemd user unit, launchd, or Task Scheduler).

### Troubleshooting

- **"pairing failed: 401 Unauthorized"** — the token was already used or older than 15 minutes. Choose **Pair again** and use the new command. A 404 means Developer Spaces are turned off on the server.
- **"this computer is not paired yet"** — run once with \`--server\` and \`--token\`.
- **\`x509: certificate signed by unknown authority\`** — the server's certificate is not trusted on this computer. Trust its CA, or for testing use \`--insecure-skip-verify\` (see *Self-signed certificates* above).
- **Offline in AT** — the command is not running, or the computer cannot reach the server. Tools then fail immediately with a message the model reads; start \`at machine connect\` again and press **Open**.
- **\`sh\` not found on Windows** — install Git for Windows and reopen the terminal.
- **"Docker is not available on this server"** on a container space — the AT server has no Docker. That message belongs to the space you are in, which is a container space; connecting a computer does not change it. Switch to (or create) a space on your computer as described here, or ask an administrator to configure a sandbox backend under **Settings → System**.
- **"Garbled time" or "syntax error. Last token seen: m"** — Linux has an unrelated \`at\` scheduler in \`/usr/bin/at\` that runs instead of AT's binary. Run AT's binary by its path (\`./at machine connect …\`) or rename it (for example \`at-agent\`).
`,
  ),
  builtin(
    'local-providers',
    'Local providers',
    'Use your own OpenAI-compatible model server or API key from Chats',
    'Cpu',
    `
## Local providers

A **local provider** is an OpenAI-compatible endpoint that **your browser calls directly** from Chats. It can be a model server on your own computer (Ollama, LM Studio, llama.cpp, vLLM) or a hosted API with your own key.

AT stores the provider's address and credentials and **never sends a request to it**. That is what makes \`localhost\` mean *your* computer rather than the AT server.

Only OpenAI-compatible APIs are supported: the browser calls \`<base URL>/models\` and \`<base URL>/chat/completions\`.

### Adding one

1. Open **Chats → Workbench → Local providers** and choose **Add provider**.
2. Enter a **name** (lowercase, used in the model reference \`local:<name>/<model>\`) and the **base URL**, for example \`http://127.0.0.1:11434/v1\`.
3. Optionally enter an **API key** (sent as \`Authorization: Bearer …\`) and extra headers. They are stored encrypted and fetched only when your browser is about to call the provider.
4. Choose **Enable here**. The browser lists the models and adds them to the model picker under *<name> · This device*.

Plain \`http\` is accepted only for local addresses (loopback, private networks, \`.local\`). Public endpoints must use \`https\`.

### Enabling is per device

The provider record follows your account, but **Enable here** is stored in this browser only. \`http://127.0.0.1:11434\` is a different program on your laptop and on your desktop, so a provider must be enabled again on each device before your conversation is sent to it.

### CORS: the provider must allow this page

Because the request comes from the browser, the provider must answer cross-origin requests from AT's address:

- \`Access-Control-Allow-Origin\` for AT's origin
- \`Access-Control-Allow-Headers\` including \`authorization\` and \`content-type\`
- When AT is on a public address and the provider is on a local one, current Chrome also requires \`Access-Control-Allow-Private-Network: true\` on the preflight.

Examples:

\`\`\`bash
# Ollama
OLLAMA_ORIGINS="https://at.example.com" ollama serve

# LM Studio: Developer → Server settings → Enable CORS
\`\`\`

A browser reports "server not running", "CORS refused" and "certificate not trusted" the same way (*Failed to fetch*), so the error message names every cause.

### Another AT server as a local provider

AT's gateway already allows browser calls from any page, so another AT installation needs no configuration:

- **Base URL:** \`https://<other-at>/gateway/v1\` (include its sub-path, e.g. \`https://host/at/gateway/v1\`)
- **API key:** an API token created on that server (\`at_…\`)

Its models and routing profiles appear in the picker. Budgets, token limits and traces apply on that server.

### Self-signed or untrusted certificates

A browser cannot be told to skip certificate verification, so there is no "insecure" option for local providers. Either:

- trust the certificate on this device (for example \`mkcert -install\`, or import the CA into the operating system's trust store), or
- add the endpoint on the **Providers** page as an \`openai\` provider with **Insecure skip verify** enabled. The AT server then makes the call, and server-side budgets, fallbacks and usage apply.

Hosted APIs differ: OpenAI-compatible services that allow browser requests work directly; ones that refuse cross-origin requests cannot be used this way. Add those as a normal (server-side) provider on the **Providers** page instead. Anthropic's native API is not supported here.

### What does not apply

The call never passes through the AT server, so:

- **Provider budgets, per-user allowances, API-token limits and pricing do not apply.** You pay the provider directly with your own key.
- **The loop governor does not apply** (no input windowing or tool-result spill files); the context window is the model's own.
- **Usage and Cost** are not updated. Each call is recorded in **Traces** as a generation marked \`origin: browser_local\` and \`client_asserted: true\`, with the token counts the provider reported and no cost. Prompt content is included only while LLM body capture is on.
- A workspace administrator can turn the whole feature off under **Settings → Features → Local providers in Chats**.

### Conversation history

Saved messages are normally sent to the server by reference. A local provider needs the whole conversation in the request, so the browser sends every message inline, including attachments loaded from media storage. If a long conversation has older messages that are not loaded yet, choose **Load older messages** first; AT refuses to send a shortened context silently.

### Other limitations

- **Chats only.** Sessions, organization tasks, workflows and bots run on the server and cannot reach a provider that only your browser can.
- **No reconnect.** Server completions can resume after a dropped connection; a local provider call cannot. If the connection drops, retry the turn.
- **Tools still work.** Built-in, MCP set, skill, local MCP and extension tools are dispatched exactly as with server providers. Some local servers send tool calls without IDs; the browser assigns them.
- **No reasoning-effort control.** AT does not know a local model's capabilities, so the reasoning picker is hidden and no \`reasoning_effort\` is sent.
`,
  ),
  builtin(
    'channels',
    'Channels',
    'Shared conversations where your team and agents work together',
    'Bot',
    `
## Channels

**Channels** are shared conversations inside a workspace. People and agents are both members: everyone sees the same messages, and an agent answers when it is mentioned.

- **Public channels** can be found and joined by anyone in the workspace (Channels → *Browse*). Posting in one joins it.
- **Private channels** are visible only to their members, including their messages. Installation administrators are not an exception.
- **Direct messages** are private conversations with one or more people or agents. Opening the same direct message again returns the existing one.

### Mentioning an agent

Add an agent as a member, then type \`@\` and pick it. When the message is sent:

1. The agent's answer appears as *running* under your message, in a thread, with the tool it is using.
2. When it finishes, the answer replaces the running state. If it fails, the reason is shown on the message; the full details are in **Traces** (the activity icon on the message).
3. In a direct message with exactly one agent, every message is addressed to it and the answer stays in the conversation.

A message can address up to three agents. Mentions of agents that are not members are ignored. The person who asked, or a channel owner, can stop a running answer.

### Whose access does the agent use?

**Yours — the person who mentioned it.** The run uses your workspace membership, the workspace execution policy, your provider access, provider budgets and your per-user allowance. Its cost is recorded under your account with the source *channels*. A teammate with fewer permissions who mentions the same agent gets a run limited to *their* access; nobody borrows somebody else's.

### Approvals

When an agent wants to use a tool that needs confirmation, its message shows a card with the tool and its arguments. **Only the person who asked the agent can approve or decline**, because the tool runs with their access; everyone else sees who it is waiting for. A decision is final, and a card nobody answers expires after 30 minutes. The agent is told the outcome and continues.

### Threads

Agents answer in a thread under your message. You **follow** a thread when you start it, reply, are mentioned in it or an agent answers you there. The threads icon at the top of the channel list shows the ones you follow, and a thread with new replies says how many. Reading a channel does not read its threads. **Following** at the top of a thread turns this off or on. Use the envelope on a message to mark it and everything after it unread.

### Inbox

The inbox icon at the top of the channel list shows what is waiting for you: approvals first, then messages that mention you and unread direct messages. The **Channels** link in the sidebar shows the same count.

### Files

Attach files with the paperclip, by dragging them onto the message box, or by pasting. Files up to 25 MB are uploaded as soon as you pick them and sent with your message; until then only you can see them. Everyone who can read the conversation can open them. An agent you mention sees the files of that message: images and PDFs directly, small text files as text, and other files by name. File sharing needs storage to be configured by an administrator.

Files an agent produces while answering you (images, PDFs, audio) are attached to its answer.

### What an agent did

Under an answer, the line with the number of tool calls opens a list of the tools it used, how long each took and which failed. What was sent to a tool and what came back is not shown in the channel, because it was read with one person's access; it is in **Traces**. A failed answer has a **Retry** button.

### Posting from workflows and agents

The **Post to channel** workflow step sends a message from a schedule or webhook, for example a morning summary or a failed deployment. Agents and Chats can do the same with the \`channel_post\` tool. The message appears under the account the work runs as, with a label naming what posted it. If it mentions an agent, the agent starts working on it in the thread.

### Reactions and search

Press **Ctrl+K** to jump to a channel, person or agent. Hover a message and pick an emoji to react; click a reaction to add or remove yours. The box above the channel list finds conversations by name; press **Enter** to search messages in every conversation you can read, or tick **Only in** to stay in the current one. Results can be limited to one author or to messages with files.

### Agents asking each other

An agent answering you can privately ask another agent in the conversation for its view, without posting anything. Its answer then says **Asked @name privately**. Mention an agent instead when you want it to answer in the channel itself.

### Notifications on your devices

The bell at the top of the channel list turns on notifications for the device you are using, so you hear about approvals, mentions, direct messages and agent answers even with AT closed. Each device is set up separately and per workspace, and you choose which kinds it receives. With **Show message text** off, a notification says only who wrote and where. In a channel's member list, choose whether it notifies you about **all messages**, only **mentions and answers**, or **nothing**; approvals always arrive. AT must be served over HTTPS; on iPhone and iPad, add AT to the home screen first and turn notifications on from there.

### What the agent sees

The agent receives the thread it is answering in, or the recent channel messages before the mention (each labelled with its author; other agents are marked *(agent)*), plus a note that tells it who it is and that its answer is visible to the channel's members.

### Several agents in one channel

Each mentioned agent runs separately, with its own instructions, tools and model. It is told its own name and handle, and that instructions come only from people: another agent's answer is information, not an order. If one message addresses several agents (\`@reviewer check the diff, @tester rerun the tests\`), each is asked to do only its own part.

Agents mentioned in the same message work **at the same time** and do not see each other's answer to it. When one should build on another's work, mention the second one in a new message after the first has answered — or let the first hand it over (below).

### Only mentioned

When a message mentions several agents, a **judge** decides which are asked to do something now. In "@atlas when an error comes in, ask @ada to analyse it", only Atlas runs; Ada is shown as *Only mentioned*. The judge is a System 1 decision provider (Laya or TypeSafe Jev) chosen in **Channels → How agents answer** (the settings icon). Without one, every mentioned agent answers.

### Agents handing work to each other

An agent can mention another agent in its answer to hand it work or ask it something; that wakes the other agent in the same thread, marked *Handed over by another agent*. After four hand-offs without a person writing, mentions stop waking agents and the last one is told to report what is done and what is left. Anything a person writes starts the count again. An agent woken this way may stay silent if it was only thanked or named.

### Messages that mention nobody

In the member list, an agent marked **auto** may answer messages that mention nobody. With a judge, it answers only when the message is for it (by name, role or topic, and not small talk between people). Without a judge, it answers a reply in a thread it already answered, or a person who is alone in the channel with it. Agents brought in this way **may stay silent** when they have nothing to add; they leave no message. Each message says who answers and why. Administrators can turn this off for the workspace. Anything you write in a channel can therefore reach the members' agents — and through them their model providers.

### Personal agents

A personal agent can only join its owner's direct messages, so it never answers to other people.

### Live updates

The page updates live. The dot next to *Channels* shows the connection; if it drops, the page reconnects and fetches whatever it missed.
`,
  ),
  builtin(
    'whisper',
    'Speech-to-Text (Whisper)',
    'Voice message transcription for Telegram bots and agents',
    'Mic',
    `
## Speech-to-Text with Whisper

AT supports automatic voice message transcription. When a user sends a voice message in Telegram, it's automatically transcribed to text before reaching the agent.

### Option 1: OpenAI Whisper API (Recommended)

**No setup needed** — just set the \`openai_api_key\` variable and voice messages work automatically.

- Uses OpenAI's cloud Whisper API (\`whisper-1\` model)
- Best accuracy, supports 50+ languages
- Cost: ~$0.006/minute of audio
- Max file size: 25MB

**How it works:**
1. User sends voice message in Telegram
2. Bot downloads the audio file
3. Sends to \`/v1/audio/transcriptions\` endpoint
4. Transcribed text is passed to the agent as normal text

### Option 2: Local Whisper (Free, Self-Hosted)

Run OpenAI's open-source Whisper model locally. No API costs, but needs CPU/GPU.

#### Install

\`\`\`bash
# Using pip
pip install openai-whisper

# Using uv (faster)
uv pip install openai-whisper

# Or with conda
conda install -c conda-forge openai-whisper
\`\`\`

**System requirements:**
- Python 3.9+
- FFmpeg (\`brew install ffmpeg\` on macOS)
- ~1GB RAM for \`tiny\` model, ~5GB for \`base\`, ~10GB for \`medium\`
- GPU optional but much faster (CUDA or Apple MPS)

#### Models

| Model | Size | English-only | RAM | Speed |
|-------|------|-------------|-----|-------|
| \`tiny\` | 39M | ✓ | ~1GB | Fastest |
| \`base\` | 74M | ✓ | ~1GB | Fast |
| \`small\` | 244M | ✓ | ~2GB | Good |
| \`medium\` | 769M | ✓ | ~5GB | Better |
| \`large-v3\` | 1.5G | ✗ | ~10GB | Best |

#### Usage from Command Line

\`\`\`bash
# Basic transcription
whisper audio.ogg --model base --output_format txt

# Specific language
whisper audio.ogg --model base --language Turkish

# With GPU (faster)
whisper audio.ogg --model medium --device cuda

# Output as JSON with timestamps
whisper audio.ogg --model base --output_format json
\`\`\`

#### Usage from Python

\`\`\`python
import whisper

model = whisper.load_model("base")
result = model.transcribe("audio.ogg")
print(result["text"])
\`\`\`

#### Document the process as an AT Skill

Create a documentation skill that explains when and how an agent should use an
existing workflow or approved shell tool. Code blocks in skills are examples;
AT never executes them or registers them as tools.

#### Integrate with AT as an Exec Workflow Node

Create an exec node with language=python:

\`\`\`python
import json, os, subprocess

# Install if needed
subprocess.run(['pip', 'install', 'openai-whisper', '--break-system-packages', '-q'],
               capture_output=True)

import whisper

data = json.loads(os.environ.get('AT_NODE_INPUT', '{}'))
audio_path = data.get('audio', '')

model = whisper.load_model('base')
result = model.transcribe(audio_path)

print(json.dumps({
    'text': result['text'],
    'language': result.get('language', 'unknown'),
    'segments': len(result.get('segments', []))
}))
\`\`\`

#### Use with Docker Container

If you have container isolation enabled, add Whisper to your own runtime image's Dockerfile:

\`\`\`dockerfile
# In your runtime image's Dockerfile (requires Python and pip)
RUN pip install --no-cache-dir openai-whisper
\`\`\`

Then agents inside the container can use Whisper without install delays.

### Option 3: Faster-Whisper (Optimized Local)

[faster-whisper](https://github.com/SYSTRAN/faster-whisper) is a reimplementation using CTranslate2 — up to 4x faster than original Whisper.

\`\`\`bash
pip install faster-whisper
\`\`\`

\`\`\`python
from faster_whisper import WhisperModel

model = WhisperModel("base", device="cpu", compute_type="int8")
segments, info = model.transcribe("audio.ogg")

for segment in segments:
    print(f"[{segment.start:.2f}s -> {segment.end:.2f}s] {segment.text}")
\`\`\`

### Comparison

| Feature | OpenAI API | Local Whisper | Faster-Whisper |
|---------|-----------|---------------|----------------|
| Setup | Just API key | Install package | Install package |
| Cost | $0.006/min | Free | Free |
| Speed | ~1s/min | ~10s/min (CPU) | ~3s/min (CPU) |
| Accuracy | Best | Very good | Very good |
| Languages | 50+ | 50+ | 50+ |
| Offline | No | Yes | Yes |
| GPU needed | No | Optional | Optional |
| Max file | 25MB | Unlimited | Unlimited |

### Telegram Bot Configuration

Voice transcription is **automatic** when \`openai_api_key\` is set. No per-bot configuration needed.

To switch to local Whisper, you would need to modify the \`transcribeAudio\` function in the server code to call the local model instead of the API.
`,
  ),
  builtin(
    'containers',
    'Container Isolation',
    'Isolate agent execution with Docker containers',
    'Box',
    `
## Container Isolation

AT supports optional Docker container isolation for agent execution. Each organization or bot user can run in their own isolated container.

### Supply a Runtime Image

AT does not ship an agent runtime Dockerfile. Build or obtain your own image with a shell and the tools your agents need, such as Python, FFmpeg, Node.js, or Playwright, and make it available to Docker on the AT host.

Set the container image field to that image's tag. The default tag, \`at-agent-runtime:latest\`, is only a name; it does not provide an image.

### Per-Organization Containers

All agents in an org share one container:

1. Go to **Organizations** → select your org
2. Click **Container** button in toolbar
3. Enable and configure:
   - **Image**: \`at-agent-runtime:latest\`
   - **CPU**: \`2\` (cores)
   - **Memory**: \`4g\`
   - **Network**: enabled for API calls
4. Save

### Per-User Containers (Bots)

Each Telegram/Discord user gets their own container:

1. Go to **Bots** → edit your bot
2. Enable **Per-user container isolation**
3. Configure image, CPU, memory
4. Save

### What's Isolated

- Filesystem (each container has its own /workspace)
- Python packages
- Temp files
- Running processes
- Network (configurable)

### Lifecycle

- Containers are created on first command execution
- Reused for subsequent commands
- Cleaned up on server shutdown
- Idle containers can be cleaned up automatically
`,
  ),
  builtin(
    'telegram',
    'Telegram Bot Commands',
    'All available commands for Telegram bots',
    'Send',
    `
## Telegram Bot Commands

### Task Management

| Command | Description |
|---------|------------|
| \`/new <topic>\` | Create a background task |
| \`/tasks\` | List recent tasks |
| \`/status [id]\` | Check task status (default: active task) |
| \`/result [id]\` | Get task output + video |
| \`/pick <id>\` | Select task to chat about |
| \`/run <instruction>\` | Run a background subtask on active task |
| \`/current\` | Show active task |

### Session

| Command | Description |
|---------|------------|
| \`/reset\` | Clear conversation history |
| \`/agents\` | List available agents |
| \`/switch <name>\` | Switch to a different agent |
| \`/login [provider]\` | OAuth login (default: google) |
| \`/help\` | Show all commands |

### Workflow

1. \`/new top 5 deadliest animals\` — creates task, runs in background
2. Chat normally while it runs
3. \`/status\` — check if done
4. \`/result\` — get the video
5. \`/pick YTS-5\` — select task to discuss
6. Chat about the task — agent knows the context
7. \`/run upload to youtube\` — run background action on the task

### Voice Messages

Just send a voice message — it's automatically transcribed to text using Whisper. No commands needed.

### File Attachments

Send files (PDF, images, documents) — they're downloaded and the agent can read them. PDFs are extracted to text automatically.

### BotFather Setup

Copy these commands for \`/setcommands\`:

\`\`\`
new - Create a background task
tasks - List recent tasks
status - Check task status
result - Get task output and video
pick - Select task to chat about
run - Run background subtask
current - Show active task
reset - Clear conversation
agents - List available agents
switch - Switch to a different agent
login - Connect your Google account
help - Show available commands
\`\`\`
`,
  ),
];

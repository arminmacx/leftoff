<p align="center">
  <img src="web/assets/favicon.svg" width="84" height="84" alt="">
</p>

<h1 align="center">leftoff</h1>

<p align="center">
  A memory for your AI coding tools, so every new session starts where the last one stopped.<br>
  Free, open source, and it runs on your own computer.
</p>

<p align="center">
  <a href="#install">Install</a> ·
  <a href="#how-a-session-goes">How it works</a> ·
  <a href="#one-computer-or-several">Local or server</a> ·
  <a href="#troubleshooting">Troubleshooting</a>
</p>

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: light)" srcset="assets/readme/overview-light.png">
    <img src="assets/readme/overview-dark.png" alt="The leftoff dashboard: where you left off in billing-api, the latest notes across projects, and a card for each project" width="900">
  </picture>
</p>

Close a session in Claude Code, Codex or Copilot and the next one starts from nothing. You explain the task again, the agent reads the same files again, and the decisions you made yesterday are gone.

leftoff watches your sessions and keeps short notes: what you asked, where the agent stopped, which files changed, which tests failed and then passed, the commits it made, and the answers you gave to its questions. When a new session opens, the agent gets a summary of a few hundred tokens with exactly that. It can search the rest of the memory when it needs more.

No AI model writes these notes. They come from what your tools already record, so leftoff costs nothing to run and needs no account or API key. In local mode nothing leaves your computer.

## What you get

- **The next session knows where you stopped.** The summary names the task, the last answer, open to-dos and edited files. A typical one is 150 to 400 tokens.
- **Search across everything.** Type a question in plain words ("why did refunds break") and leftoff finds the matching notes, even when they use other words. A small search model is built in; nothing is downloaded.
- **A dashboard to look around.** Projects, sessions, notes by day, a graph of how notes and files connect, and settings. Light and dark, and it works on a phone.
- **Several tools, one memory.** Each tool keeps its own memory per project. Switch on sharing for a project and every tool reads all of it.
- **One computer or a whole network.** Run leftoff on one machine, or run a leftoff server in Docker that every computer on your network uses.

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: light)" srcset="assets/readme/project-light.png">
    <img src="assets/readme/project-dark.png" alt="A project page: what the next session is told, recent sessions, and how many changes, bug fixes, decisions and gotchas the project has" width="900">
  </picture>
</p>

## Works with

| Tool | What leftoff records |
|---|---|
| Claude Code | prompts, replies, file reads and edits, shell commands and their results, tasks, your answers to its questions, commits |
| Codex CLI | prompts, replies, file reads and edits, shell commands and their results, commits |
| GitHub Copilot CLI | prompts, replies, file reads and edits, shell commands and their results, commits |
| Antigravity CLI | prompts, replies, file reads and edits, shell commands and their results, commits |

Each connected tool also gets four memory tools it can call on its own: `search`, `get`, `timeline` and `save`.

## Install

**macOS and Linux**

```sh
curl -fsSL https://raw.githubusercontent.com/arminmacx/leftoff-mem/main/install.sh | sh
```

**Windows** (PowerShell)

```powershell
irm https://raw.githubusercontent.com/arminmacx/leftoff-mem/main/install.ps1 | iex
```

The script downloads the build for your system from the latest release, checks it against the published checksums, installs it (`~/.local/bin` on macOS and Linux, `%LOCALAPPDATA%\Programs\leftoff` on Windows) and starts `leftoff install`. You can also download an archive from the [releases page](https://github.com/arminmacx/leftoff-mem/releases) and run `leftoff install` yourself.

`leftoff install` asks two or three questions:

1. **Where should the memory live?** On this computer, or on a leftoff server.
2. **Which AI tools should it connect?** It lists the ones it finds and connects the ones you pick.
3. With a server, it offers to send this computer's existing notes there, so you don't start empty.

Then start a new session in one of your tools. Work as usual. The session after that starts with leftoff's summary.

## How a session goes

1. While you work, each tool calls leftoff through its hooks. The hook writes the event to a file on disk and returns at once: it takes about 3 ms, and the tool never waits for anything else.
2. A small background program, the helper, reads those events every second and turns them into notes with plain rules. A turn that changed files becomes a "change" note. A test that failed and then passed after an edit becomes a "bug fix". Your answer to the agent's question becomes a "decision". A commit becomes a "commit" note.
3. When a new session starts, the hook asks the helper for the summary and hands it to the agent.
4. During the session the agent can search the memory itself with the memory tools.

<p align="center">
  <img src="assets/readme/search-dark.png" alt="Searching for 'why did refunds break' finds a bug fix, a decision and a change about EUR refunds, matched by meaning" width="900">
</p>

## One computer or several

| | On this computer | On a leftoff server |
|---|---|---|
| Good for | one computer | several computers sharing one memory |
| Needs | nothing else | Docker on one machine in your network |
| Where the memory lives | this computer | the server |
| Dashboard | `leftoff ui` opens it | `https://<server>:47475` |
| Search model runs on | this computer | the server |

### Run the server on this computer

Choose *On a leftoff server*, then *Run it on this computer*. The installer checks that Docker is installed and running (it offers to install it if not), starts the server, and connects this computer as the first device. It then shows you the admin login for the server's dashboard, once. Keep the password and the recovery code.

### Run the server on another machine

On any machine with Docker, start the server with one command:

```sh
docker run -d --name leftoff-server --restart unless-stopped \
  -p 47475:47475 -v leftoff-data:/data ghcr.io/arminmacx/leftoff-server:latest
```

Using a Docker web interface such as Portainer or Dockhand? Add a stack with this compose file:

```yaml
services:
  leftoff:
    image: ghcr.io/arminmacx/leftoff-server:latest
    restart: unless-stopped
    ports:
      - "47475:47475"
    volumes:
      - leftoff-data:/data
volumes:
  leftoff-data:
```

Then:

1. Open `https://<that machine's address>:47475` in a browser. The browser warns about the certificate once, because the server makes its own. Continue.
2. The page shows a pairing code. Copy it.
3. On a computer with your AI tools, run `leftoff install`, choose *On a leftoff server* and *It already runs*, and paste the code. That computer becomes the first device and receives the admin login.
4. For every other computer, sign in to the dashboard, open **Settings → Devices → Add a device**, and paste the new code into `leftoff install` on that computer.

The computers need to reach port 47475 on the server, so allow it in the server's firewall if it has one.

<details>
<summary>What the server does about security</summary>

- Everything runs over HTTPS. Each computer checks the server's certificate by its fingerprint, which travels inside the pairing code.
- A pairing code works once and expires after 15 minutes. The first one, shown before anyone has set the server up, also stops working after use.
- Computers get their own keys, which you can remove in **Settings → Devices**. A computer's key can send and read memory, nothing else.
- The admin password is stored with Argon2id. After five wrong attempts from one address, each new attempt has to wait longer, up to 15 minutes.
- Folders marked private in the server's settings are left out on each computer, before anything is sent.
- If the server is down, your tools keep working. Each computer keeps what it records until the server is back, and a new session starts with the last summary it saved.

</details>

## The dashboard

Open it with `leftoff ui` (on a server: its address in a browser).

- **Overview**: where you left off, the latest notes from every project, and a card per project.
- **Search**: type words, a file name or an error message. Press `/` anywhere to jump here.
- **Project**: what the next session will be told (with its token count), recent sessions, every note by day, a switch to share the memory between tools, and a delete button that removes the project's memory.
- **Graph**: one project at a time, with its notes and files around it. Click a note to read it.
- **Settings**: private folders, search by meaning, snapshots and a database check. On a server also devices and your login.

<p align="center">
  <img src="assets/readme/graph-dark.png" alt="The graph of a project: notes of each type and the files they touch around the project" width="900">
</p>

## Your data

All of it is in one folder:

| System | Folder |
|---|---|
| Linux | `~/.local/share/leftoff-mem` |
| macOS | `~/Library/Application Support/leftoff-mem` |
| Windows | `%LOCALAPPDATA%\leftoff-mem` |

It holds a SQLite database, snapshots of it, and logs. leftoff takes a checked snapshot within ten minutes of every change and keeps a week of them. If the database ever gets damaged, by a power cut for example, leftoff puts the damaged file aside and restores the newest good snapshot by itself on the next start.

Some things never get stored:

- Text that looks like a password, key or token is replaced before anything is saved.
- Anything you write between `<private>` and `</private>` in a prompt is dropped.
- Nothing from a folder you mark private in **Settings → Private folders** is recorded, and nothing from it is shown to an AI.

leftoff sends nothing anywhere: no telemetry, no update checks, no account. The only network traffic is between your computers and your own leftoff server, if you run one.

## Commands

| Command | What it does |
|---|---|
| `leftoff install` | set leftoff up, or change the setup |
| `leftoff ui` | open the dashboard |
| `leftoff connect <tool>` | connect one tool: `claude-code`, `codex`, `copilot-cli` or `antigravity` |
| `leftoff disconnect <tool>` | remove leftoff from one tool |
| `leftoff pair <code>` | connect this computer to a leftoff server |
| `leftoff unpair` | stop using the server and go back to this computer's own memory |
| `leftoff meaning check` | test search by meaning |
| `leftoff db check` | run a full consistency check of the database |
| `leftoff uninstall` | remove leftoff (asks before deleting your memory) |
| `leftoff version` | show the version |

## Troubleshooting

<details>
<summary>The next session doesn't get a summary</summary>

The summary needs one finished session in that project first. If one exists, run `leftoff ui`: if the dashboard doesn't open, the helper isn't running. It starts with the next AI session, or run `leftoff serve` yourself. Problems are written to `logs/hook.log` and `logs/leftoff.log` in the data folder.
</details>

<details>
<summary>Search only finds exact words, or Settings says "Not working"</summary>

Open **Settings → Search by meaning**: it says what failed. Click **Try again**, or run `leftoff meaning repair`, which rewrites the search model's files from the copy inside leftoff. leftoff also repairs and retries by itself within a minute. `leftoff meaning check` tests everything and ends with exit code 0 when search works. If it says the copy inside leftoff is damaged too, reinstall leftoff; your notes aren't affected.
</details>

<details>
<summary>A computer can't reach the server</summary>

Check that the server answers in a browser at `https://<server>:47475` from that computer. If it doesn't, the server's firewall (or one between the two) is probably blocking port 47475. While the server is unreachable your tools keep working; the computer keeps what it records and sends it when the server is back.
</details>

<details>
<summary>I forgot the server's admin password</summary>

On the sign-in page, choose **Forgot the password?** and enter the recovery code you got when the server was set up. Lost that too? Run this on the server machine:

```sh
docker exec leftoff-server leftoff server reset-admin
```

It prints a new password and recovery code.
</details>

<details>
<summary>macOS or Windows says the program is from an unknown developer</summary>

leftoff isn't signed yet. Installing with the script above avoids the macOS warning. If you downloaded the archive in a browser, allow it once in **System Settings → Privacy & Security** (macOS) or choose **More info → Run anyway** (Windows).
</details>

<details>
<summary>Search by meaning uses too much memory</summary>

The search model uses about 130 MB while it's working and is released five minutes after the last search or new note. On a computer with little memory you can switch it off in **Settings → Search by meaning**; search then matches your words only.
</details>

## Uninstall

```sh
leftoff uninstall
```

It removes leftoff from every connected tool, stops it, and asks before deleting your memory (the default keeps it). A leftoff server on Docker stays until you remove its container: `docker rm -f leftoff-server`, plus `docker volume rm leftoff-data` to delete its memory.

## Build from source

You need Go 1.27 or newer.

```sh
git clone https://github.com/arminmacx/leftoff-mem.git
cd leftoff-mem
CGO_ENABLED=0 go build -o leftoff ./cmd/leftoff
./leftoff install
```

Run the tests with `go test ./...`. The server image builds from the `Dockerfile` in this folder.

## License

leftoff is under the [MIT License](LICENSE). The built-in search model, [all-MiniLM-L6-v2](https://huggingface.co/sentence-transformers/all-MiniLM-L6-v2), is under the Apache License 2.0, and the dashboard's fonts are under the SIL Open Font License. Their license texts come with every download, in `third-party-licenses`.

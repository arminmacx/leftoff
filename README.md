<p align="center">
  <img src="web/assets/favicon.svg" width="84" height="84" alt="">
</p>

<h1 align="center">leftoff</h1>

<p align="center">
  Your AI coding tools forget everything when a session ends.<br>
  leftoff remembers for them, so the next session picks up where you left off.
</p>

<p align="center">
  <a href="https://github.com/arminmacx/leftoff/actions/workflows/ci.yml"><img src="https://github.com/arminmacx/leftoff/actions/workflows/ci.yml/badge.svg" alt="Tests"></a>
  <a href="https://github.com/arminmacx/leftoff/actions/workflows/release.yml"><img src="https://github.com/arminmacx/leftoff/actions/workflows/release.yml/badge.svg" alt="Release build"></a>
  <a href="https://github.com/arminmacx/leftoff/releases"><img src="https://img.shields.io/badge/download-Windows%20%7C%20macOS%20%7C%20Linux-6e56cf" alt="Downloads for Windows, macOS and Linux"></a>
  <a href="https://github.com/arminmacx/leftoff/pkgs/container/leftoff-server"><img src="https://img.shields.io/badge/docker-ghcr.io%2Farminmacx%2Fleftoff--server-2496ED" alt="Server image on GitHub Container Registry"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-MIT-blue" alt="MIT License"></a>
  <img src="https://img.shields.io/badge/go-1.27-00ADD8" alt="Go 1.27">
</p>

<p align="center">
  <a href="#get-started">Get started</a> ·
  <a href="#open-the-dashboard">Open the dashboard</a> ·
  <a href="#use-it-on-several-computers">Several computers</a> ·
  <a href="#when-something-goes-wrong">Help</a>
</p>

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: light)" srcset="assets/readme/overview-light.png">
    <img src="assets/readme/overview-dark.png" alt="The leftoff dashboard: where you left off in billing-api, the latest notes across projects, and a card for each project" width="900">
  </picture>
</p>

## What it does

You work with Claude Code, Codex or another AI tool. You stop for the day. Tomorrow you open a new session and it remembers nothing: you explain the task again, it reads the same files again, and yesterday's decisions are gone.

With leftoff, the AI gets a short note about where you stopped, right as the new session starts. You don't see the note in your chat; the AI reads it before your first message. It looks like this:

```text
leftoff memory · billing-api · last session 2 h ago
Asked: move the Redis cache into its own package
Stopped at: Moved the Redis cache into internal/cache behind a small interface.
Open tasks: Switch the invoice list to the new cache
Edited: internal/cache/cache.go, internal/cache/redis.go, internal/api/handlers.go
```

That's usually 150 to 400 tokens, so it costs almost nothing. If the AI needs more, it can search everything leftoff has kept about the project. To check, ask the AI "where did we leave off?" at the start of a session, or open the project in the dashboard: **What the next session is told** shows the exact text.

leftoff writes these notes itself from what happens in your sessions: what you asked, what changed, which tests failed and then passed, the commits, and your answers to the AI's questions. No AI model is involved in that, so there's nothing to pay and no account to make. It's free and open source, and your memory stays on your computer.

## Get started

There are three ways to install leftoff. They all give you the same leftoff; pick the one that fits.

| Way | Best for | Memory |
|---|---|---|
| [**A. One line in a terminal**](#a-one-line-in-a-terminal-recommended) (recommended) | any AI tool, or several | on this computer or on a leftoff server: it asks |
| [**B. From inside Claude Code**](#b-from-inside-claude-code-as-a-plugin) | Claude Code only | on this computer |
| [**C. Download it yourself**](#c-download-it-yourself) | when you'd rather not run a script | it asks, as in A |

### A. One line in a terminal (recommended)

**1. Run the installer.** Open a terminal and paste one line.

On macOS or Linux:

```sh
curl -fsSL https://raw.githubusercontent.com/arminmacx/leftoff/main/install.sh | sh
```

On Windows, in PowerShell:

```powershell
irm https://raw.githubusercontent.com/arminmacx/leftoff/main/install.ps1 | iex
```

It downloads leftoff from the [releases page](https://github.com/arminmacx/leftoff/releases), checks it against the release's checksums, and puts it in its own folder on your PATH (`~/.local/bin` on macOS and Linux, `%LOCALAPPDATA%\Programs\leftoff` on Windows).

**2. Answer a few questions.** The installer asks:

- where your memory should live: on this computer (the usual choice), or on a leftoff server that several computers share (see [Use it on several computers](#use-it-on-several-computers))
- which of your AI tools to connect (it lists the ones it found)

**3. Accept leftoff's plugin in Claude Code.** If you connect Claude Code, the installer adds leftoff as a plugin from GitHub, and Claude Code shows you the command that plugin runs: it only starts the leftoff you just installed. Answer `y`. The plugin then also shows in the Claude desktop app's plugin list. If you answer `n`, or GitHub can't be reached, leftoff adds the plugin from its own folder instead. It works the same, in the terminal and in the desktop app, but the desktop app doesn't list it.

**4. Work as usual.** Start a new session in a connected tool. When that session has finished, the next one in the same project gets leftoff's note.

A terminal that was already open doesn't see leftoff's folder on the PATH yet: open a new one. On Windows, close the terminal app completely (every window, also VS Code) and open it again.

### B. From inside Claude Code, as a plugin

Only use Claude Code? Install leftoff without leaving it. In Claude Code in a terminal, type:

```
/plugin marketplace add arminmacx/leftoff
/plugin install leftoff@leftoff
```

Claude Code shows you the command the plugin runs and asks you to accept it. That command downloads leftoff from the [releases page](https://github.com/arminmacx/leftoff/releases), checks it against the release's checksums and sets it up, with no questions. Your next message shows:

```text
◆ leftoff · installed. Your next session starts recording: start a new one, or type /clear. …
```

Start a new session (or type `/clear`) and leftoff records from then on. The plugin also shows in the Claude desktop app, which uses the same plugins.

Good to know:

- **The plugin can't ask questions**, so your memory stays on this computer. To use a leftoff server instead, or to connect other AI tools, run `leftoff install` in a terminal later (open a new terminal first, so it finds `leftoff`).
- **In the desktop app** you can add the marketplace, but it may only say that the plugin's command "has not been reviewed yet, so it was not run". Accept it once in a terminal: in Claude Code type `/plugin` and open leftoff, or run `claude plugin install leftoff@leftoff`. The desktop app then has it too.
- **Add the marketplace only once.** The desktop app and the terminal share one list of marketplaces. Adding it a second time in a different form, such as the repo's URL in one and `arminmacx/leftoff` in the other, fails with "its source doesn't match its extraKnownMarketplaces entry". When it's already added, go straight to `/plugin`.
- **Already installed leftoff with way A or C and connected Claude Code?** The plugin is already there: skip this.

### C. Download it yourself

Every build is on the [releases page](https://github.com/arminmacx/leftoff/releases). Download the one for your system, unpack it and run `leftoff install` in a terminal (on Windows: `.\leftoff.exe install`). It copies leftoff to its own folder and puts that folder on your PATH, so you can delete the download afterwards. Then go on as in A, from step 2.

On Windows the download isn't signed yet, so Windows may warn about an unknown developer: choose **More info → Run anyway**.

### Updates

Once a day leftoff asks GitHub whether a newer version is out. When one is, the line under the leftoff logo at session start says so. Run `leftoff update` in any terminal, or inside Claude Code as `! leftoff update`. It downloads the new version, checks it against the release's checksums and replaces the old one in place. Your memory and settings stay. It also updates leftoff's plugin in Claude Code; restart the Claude desktop app to see the new version there. This works the same whichever way you installed.

## Open the dashboard

The dashboard is a web page where you can read and search everything leftoff has kept.

| Your setup | Open this address in your browser |
|---|---|
| leftoff on this computer | **http://127.0.0.1:47474** (or type `leftoff ui` in a terminal) |
| leftoff server | **https://&lt;server address&gt;:47475**, for example `https://192.168.1.20:47475` |

The server's address is printed when you set it up. You can also find it on the server machine: `ipconfig` on Windows, `ip addr` on Linux, or System Settings → Network on macOS. The first time you open a server's page, your browser warns about its certificate, because the server makes its own. That's expected: choose to continue.

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: light)" srcset="assets/readme/project-light.png">
    <img src="assets/readme/project-dark.png" alt="A project page: what the next session is told, recent sessions, and how many changes, bug fixes, decisions and gotchas the project has" width="900">
  </picture>
</p>

What you'll find there:

- **Overview**: where you left off, the newest notes, and a card for each project.
- **Search**: type a question in your own words, like "why did refunds break". leftoff finds notes that mean the same thing even when they use other words. Press `/` anywhere to search.
- **Projects**: exactly what the next session will be told, your recent sessions, and every note by day. You can delete a project's memory here.
- **Graph**: a picture of one project, with its notes and the files they touch.
- **Settings**: folders leftoff should never record, backups, and (on a server) your computers and your login.

<p align="center">
  <img src="assets/readme/search-dark.png" alt="Searching for 'why did refunds break' finds a bug fix, a decision and a change about EUR refunds" width="900">
</p>

## Works with

| AI tool | Connect it with |
|---|---|
| Claude Code | `leftoff connect claude-code` |
| Codex CLI | `leftoff connect codex` |
| GitHub Copilot CLI | `leftoff connect copilot-cli` |
| Antigravity CLI | `leftoff connect antigravity` |

The installer does this for you. Each tool keeps its own memory per project; switch on sharing on a project's page and they all read the same one.

In Claude Code, leftoff is a plugin: you see it in `/plugin`, where you can turn it off and on again. When it was added from GitHub (way B, or way A when you accepted Claude Code's question), the desktop app lists it too, under **+ › Plugins › Manage plugins**. `leftoff connect claude-code -local` adds it from leftoff's own folder without asking; the desktop app then uses it but doesn't list it.

Copilot CLI asks before the AI uses any tool from another program, folder by folder. leftoff approves its four memory tools that only read (`resume`, `search`, `get`, `timeline`) in Copilot for each folder where you start a Copilot session, so from your second session in a folder Copilot no longer asks about them. Saving a note (`save`) still asks. `leftoff disconnect copilot-cli` takes approvals for those four tools out of every folder again, including any you gave Copilot yourself.

## Use it on several computers

If you code on more than one computer, run a leftoff server once and connect every computer to it. They all share one memory. The server runs in Docker, on one of your computers or on a home server.

**Set up the server**

The easy way: on the machine that should run it, run `leftoff install`, pick *On a leftoff server* and then *Run it on this computer*. The installer checks for Docker (and offers to install it), starts the server and connects that computer. It shows you an admin password and a recovery code once, so keep them somewhere safe.

Already have Docker on another machine? Start the server there with one command:

```sh
docker run -d --name leftoff-server --restart unless-stopped \
  -p 47475:47475 -v leftoff-data:/data ghcr.io/arminmacx/leftoff-server:latest
```

If you manage Docker through a web page such as Portainer or Dockhand, add a stack with this instead:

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

Then open `https://<server address>:47475`. A new server shows a pairing code: copy it.

**Connect your computers**

1. On the first computer, run `leftoff install`, pick *On a leftoff server* and then *It already runs*, and paste the code. This computer gets the admin login.
2. For each other computer, sign in to the server's page, go to **Settings → Devices → Add a device**, copy the new code, and paste it into `leftoff install` on that computer.

Your computers must be able to reach port 47475 on the server, so allow it in the server's firewall if it has one.

If the server is ever off, nothing breaks. Your computers keep what they record and send it when the server is back, and a new session starts with the last note they saved.

<details>
<summary>How the server keeps things safe</summary>

- All traffic is encrypted (HTTPS). Each computer checks it's talking to your server by the server's fingerprint, which is part of the pairing code.
- A pairing code works once and expires after 15 minutes.
- Each computer gets its own key. You can remove a computer in **Settings → Devices**, and its key stops working at once.
- The admin password is stored with Argon2id. After five wrong tries, each new try has to wait, up to 15 minutes.
- Folders you mark private on the server are left out by each computer, before anything is sent.

</details>

## Your data and privacy

Everything leftoff keeps is in one folder on your computer:

| System | Folder |
|---|---|
| Windows | `%LOCALAPPDATA%\leftoff` |
| macOS | `~/Library/Application Support/leftoff` |
| Linux | `~/.local/share/leftoff` |

leftoff backs it up by itself (a checked snapshot within ten minutes of any change, kept for a week). If the database is ever damaged, by a power cut for example, leftoff restores the last good snapshot on its own.

Some things are never kept:

- anything that looks like a password, key or token
- anything you put between `<private>` and `</private>` in a prompt
- anything from a folder you list under **Settings → Private folders**

leftoff never sends anything about you or your work to anyone: no tracking, no account. Apart from the traffic between your own computers and your own leftoff server, it makes one request a day to GitHub to see whether a newer leftoff is out. That request carries only leftoff's version. To turn it off, put `"update_check_off": true` in `settings.json` in leftoff's data folder.

## Commands

| Command | What it does |
|---|---|
| `leftoff install` | set up leftoff, or change the setup |
| `leftoff ui` | open the dashboard |
| `leftoff connect <tool>` | connect one AI tool |
| `leftoff disconnect <tool>` | remove leftoff from one AI tool |
| `leftoff pair <code>` | connect this computer to a leftoff server |
| `leftoff unpair` | stop using the server and go back to this computer's own memory |
| `leftoff update` | get the newest leftoff (`-check` only says whether there is one) |
| `leftoff uninstall` | remove leftoff (it asks before deleting your memory) |
| `leftoff version` | show which version you have |

## When something goes wrong

<details>
<summary>The AI doesn't seem to know where we left off</summary>

The full note goes to the AI. Your screen shows only a short version: under the leftoff logo when Claude Code starts, and under your first message in Copilot CLI (Copilot shows it only once you've written something). That line also says when something is in the way, for example when the server can't be reached, or that this AI tool has no earlier session in that folder yet. Ask the AI "where did we leave off?" to check. leftoff needs one finished session in that project first. Each AI tool has its own memory: what Copilot saved isn't shown to Claude Code until you turn on sharing for that project in the dashboard. Open the project in the dashboard: **What the next session is told** shows what the AI gets. If the dashboard doesn't open, leftoff isn't running: it starts with your next AI session, or run `leftoff ui` to start it now. Problems are written to the `logs` folder inside leftoff's data folder.
</details>

<details>
<summary>Codex or Antigravity on Windows records nothing</summary>

Before version 0.28.1, Codex on Windows couldn't start leftoff, so nothing was saved. Antigravity had a similar problem if you had picked your own folder for leftoff's memory. Run `leftoff update` to fix both. Codex then asks you once whether to trust leftoff: type `/hooks` in Codex and allow it.
</details>

<details>
<summary>I can't open the dashboard</summary>

On this computer the address is http://127.0.0.1:47474, and it only works on the computer itself. leftoff starts with your first AI session after you turn the computer on, and keeps running from then on. Before that first session the address doesn't answer: `leftoff ui` starts leftoff and opens the dashboard. For a server, use `https://` (not `http://`), the server's address and port 47475, and continue past the certificate warning. If the page doesn't load at all, check that the server is running and that its firewall allows port 47475.
</details>

<details>
<summary>Search only finds exact words</summary>

Open **Settings → Search by meaning**: it says what went wrong. Click **Try again**, or run `leftoff meaning repair`. leftoff also repairs it by itself within a minute. `leftoff meaning check` tests it and tells you whether it works.
</details>

<details>
<summary>A computer can't reach the server</summary>

Open `https://<server address>:47475` in a browser on that computer. If it doesn't load, a firewall between them is probably blocking port 47475. Meanwhile nothing is lost: that computer keeps what it records and sends it when the server is reachable.

If leftoff says **another program on this computer is opening leftoff's connection**, it's usually your antivirus scanning encrypted connections (for example Avast's Web Shield). It hands leftoff a copy of the server's certificate, and leftoff only trusts the exact certificate it paired with, so it refuses. Since 0.23.0 leftoff starts its connection to the server in a way these scanners don't take over, so this should no longer happen once both the server and this computer run 0.23.0 or newer. If it still does, add an exception for the server's address in the antivirus (in Avast: **Menu → Settings → General → Exceptions → Add exception → Website / Domain**). If you set the server up again, its certificate really is new: run `leftoff pair` with a new code instead.
</details>

<details>
<summary>I forgot the server's admin password</summary>

On the sign-in page, choose **Forgot the password?** and enter your recovery code. Lost that too? On the server machine, run:

```sh
docker exec leftoff-server leftoff server reset-admin
```

It prints a new password and a new recovery code.
</details>

<details>
<summary>Windows or macOS warns about an unknown developer</summary>

leftoff isn't signed yet. On Windows choose **More info → Run anyway**. On macOS, installing with the one-line command above avoids the warning; if you downloaded the file in a browser, allow it once in **System Settings → Privacy & Security**.
</details>

## Uninstall

```sh
leftoff uninstall
```

It works the same whichever way you installed. It disconnects your AI tools (also leftoff's plugin in Claude Code and the desktop app), stops leftoff, takes its folder off your PATH and deletes the program. On Windows the program is deleted a moment after the command ends, because a running program can't delete itself there. It asks before deleting your memory, and keeps it unless you say yes, so installing again picks it up. A server in Docker stays until you remove it with `docker rm -f leftoff-server` (and `docker volume rm leftoff-data` to delete its memory too).

<details>
<summary>How it works under the hood</summary>

Each AI tool calls leftoff through its hooks while you work. The hook writes the event to a file and returns in about 3 ms, so your tool never waits. A small background program reads those events every second and turns them into notes with plain rules: a turn that changed files becomes a change, a test that failed and then passed becomes a bug fix, an answer you gave becomes a decision, a commit becomes a commit note. Everything is stored in SQLite. When a session starts, leftoff builds the short note from the last session and the most useful notes. Search by meaning uses a small built-in model (all-MiniLM-L6-v2, 23 MB) that runs only while it's needed. The background program starts with your first AI session and keeps running, so the dashboard is always there. One copy serves every AI tool you use, also several at the same time. It takes about 18 MB of memory while nobody searches; search by meaning loads its model when needed and lets it go 5 minutes later. To have it quit when unused instead, put `"helper_idle_minutes": 30` in `settings.json` in leftoff's data folder: it then quits after 30 minutes without use and starts again with your next AI session. Connected tools also get four memory tools they can use on their own: `search`, `get`, `timeline` and `save`.
</details>

<details>
<summary>Build it yourself</summary>

You need Go 1.27 or newer.

```sh
git clone https://github.com/arminmacx/leftoff.git
cd leftoff
CGO_ENABLED=0 go build -o leftoff ./cmd/leftoff
./leftoff install
```

Run the tests with `go test ./...`. The server image builds from the `Dockerfile`.
</details>

## License

leftoff is free under the [MIT License](LICENSE). It includes the [all-MiniLM-L6-v2](https://huggingface.co/sentence-transformers/all-MiniLM-L6-v2) search model (Apache License 2.0) and two fonts (SIL Open Font License); their licenses come with every download.

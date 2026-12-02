// Installs leftoff the way its Claude Code plugin does on a machine
// without leftoff, then again with leftoff installed, then uninstalls it.
// Claude Code runs the plugin's command through a shell (cmd.exe on
// Windows, sh elsewhere) from the home folder and reads one line from
// stdout, the plugin folder; anything on stderr it shows the user as a
// message to check, so a good run prints nothing there.
// usage: node install-check.mjs [expected version, e.g. 0.28.0]
import { spawnSync } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";

const want = process.argv[2] || "";
const win = process.platform === "win32";
const home = os.homedir();
const command = JSON.parse(fs.readFileSync(".claude-plugin/marketplace.json", "utf8")).plugins[0].source.command;
const program = win
  ? path.join(process.env.LOCALAPPDATA, "Programs", "leftoff", "leftoff.exe")
  : path.join(home, ".local", "bin", "leftoff");
const data = win ? path.join(process.env.LOCALAPPDATA, "leftoff")
  : process.platform === "darwin" ? path.join(home, "Library", "Application Support", "leftoff")
  : path.join(home, ".local", "share", "leftoff");
let failed = false;
const check = (ok, what) => { console.log(`${ok ? "ok  " : "FAIL"} ${what}`); if (!ok) failed = true; };

function pluginCommand(label) {
  const start = Date.now();
  const r = spawnSync(command, { shell: true, cwd: home, encoding: "utf8", timeout: 600_000 });
  console.log(`\n== ${label}: exit ${r.status} in ${((Date.now() - start) / 1000).toFixed(1)} s`);
  console.log(`stdout: ${JSON.stringify(r.stdout)}\nstderr: ${JSON.stringify(r.stderr)}`);
  const lines = (r.stdout || "").split(/\r?\n/).filter(Boolean);
  check(r.status === 0, "exits 0");
  check(lines.length === 1 && path.isAbsolute(lines[0]), "prints one absolute path");
  check(lines.length === 1 && fs.existsSync(path.join(lines[0], "hooks", "hooks.json")), "the path holds the plugin");
  check(r.stderr === "", "prints nothing on stderr");
  // The command's first step leaves an empty "nul" file in the home
  // folder outside Windows; the macOS/Linux part deletes it.
  if (!win) check(!fs.existsSync(path.join(home, "nul")), "leaves no nul file behind");
}

pluginCommand("no leftoff yet");
const version = spawnSync(program, ["version"], { encoding: "utf8" }).stdout?.trim() || "";
check(version !== "" && (!want || version === `leftoff ${want}`), `installed ${version || "nothing"}${want ? ` (want ${want})` : ""}`);
check(fs.existsSync(path.join(data, "claude-welcome")), "the welcome line is waiting");
pluginCommand("leftoff installed");

console.log("\n== uninstall");
const u = spawnSync(program, ["uninstall", "-yes", "-delete-data"], { encoding: "utf8" });
console.log(`${u.stdout ?? ""}${u.stderr ?? ""}`);
check(u.status === 0, "uninstall exits 0");
// On Windows the program is deleted just after uninstall ends.
for (let i = 0; i < 60 && fs.existsSync(program); i++) await new Promise((r) => setTimeout(r, 500));
check(!fs.existsSync(program), "the program is gone");
check(!fs.existsSync(data), "the data folder is gone");
if (win) {
  const p = spawnSync("powershell", ["-NoProfile", "-Command", "[Environment]::GetEnvironmentVariable('Path','User')"], { encoding: "utf8" }).stdout;
  check(!p.toLowerCase().includes(path.dirname(program).toLowerCase()), "leftoff's folder is off the user Path");
}
process.exit(failed ? 1 : 0);

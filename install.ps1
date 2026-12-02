# leftoff installer for Windows (PowerShell).
#   irm https://raw.githubusercontent.com/arminmacx/leftoff/main/install.ps1 | iex
# Downloads the right build from the latest GitHub Release, checks it
# against the published checksums, puts it in %LOCALAPPDATA%\Programs\leftoff,
# adds that folder to your PATH and starts `leftoff install`.
# $env:LEFTOFF_VERSION = 'v1.2.3' picks a release; $env:LEFTOFF_BASE_URL a mirror.
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
# $env:LEFTOFF_PLUGIN = '1': run by leftoff's Claude Code plugin when it's
# installed. Claude Code reads one line of output, the plugin's folder, and
# shows anything on stderr as a message to check, so progress is dropped
# and only problems are written there.
$plugin = $env:LEFTOFF_PLUGIN -eq '1'
function Say($text) { if (-not $plugin) { Write-Host $text } }

$repo = 'arminmacx/leftoff'
if ($env:LEFTOFF_BASE_URL) { $base = $env:LEFTOFF_BASE_URL }
elseif ($env:LEFTOFF_VERSION) { $base = "https://github.com/$repo/releases/download/$($env:LEFTOFF_VERSION)" }
else { $base = "https://github.com/$repo/releases/latest/download" }

# Get-Big downloads with a progress bar while someone watches a terminal.
# Invoke-WebRequest's own progress display makes Windows PowerShell
# download many times slower, so it's drawn here instead.
function Get-Big($url, $file, $label) {
  if ($plugin -or [Console]::IsOutputRedirected) {
    Say "$label..."
    Invoke-WebRequest $url -OutFile $file -UseBasicParsing
    return
  }
  # The same bar as `leftoff update` draws (cmd/leftoff/progress.go).
  $barCells = 24; $redrawMs = 100; $bufBytes = 64KB
  $full = [char]0x2588; $empty = [char]0x2591
  $cols = try { [Console]::WindowWidth } catch { 0 }
  Write-Host -NoNewline "$label..."
  try {
    $req = [Net.WebRequest]::Create($url)
    if ($req -is [Net.HttpWebRequest]) { $req.UserAgent = 'leftoff-installer' }
    $resp = $req.GetResponse()
    try {
      $total = $resp.ContentLength
      $in = $resp.GetResponseStream()
      $out = [IO.File]::Create($file)
      try {
        $buf = New-Object byte[] $bufBytes
        $done = 0; $shown = [DateTime]::MinValue; $width = 0
        do {
          $n = $in.Read($buf, 0, $buf.Length)
          $out.Write($buf, 0, $n); $done += $n
          if ($n -eq 0 -or ([DateTime]::Now - $shown).TotalMilliseconds -ge $redrawMs) {
            $shown = [DateTime]::Now
            $mb = '{0:0.0}' -f ($done / 1MB)
            if ($total -gt 0) {
              $cells = [int][Math]::Floor([Math]::Min($done, $total) * $barCells / $total)
              $text = ('{0,3}%' -f [int][Math]::Floor($done * 100 / $total)) + "  $mb of " + ('{0:0.0}' -f ($total / 1MB)) + ' MB'
              $line = "$label  [" + ([string]$full * $cells) + ([string]$empty * ($barCells - $cells)) + '] ' + $text
              # A line wider than the window wraps, and each redraw would add a row.
              if ($cols -gt 0 -and $line.Length -ge $cols) { $line = "$label  $text" }
            } else { $line = "$label  $mb MB" }
            $width = [Math]::Max($width, $line.Length)
            Write-Host -NoNewline ("`r" + $line.PadRight($width))
          }
        } while ($n -gt 0)
      } finally { $out.Dispose(); $in.Dispose() }
    } finally { $resp.Dispose() }
  } finally { Write-Host '' }
}

$arch = if ($env:PROCESSOR_ARCHITECTURE -eq 'ARM64') { 'arm64' } else { 'amd64' }
$name = "leftoff_windows_$arch"
$tmp = Join-Path ([IO.Path]::GetTempPath()) ("leftoff-" + [guid]::NewGuid())
New-Item -ItemType Directory -Path $tmp | Out-Null
try {
  Get-Big "$base/$name.zip" "$tmp\$name.zip" "Downloading leftoff for windows/$arch"
  Invoke-WebRequest "$base/SHA256SUMS" -OutFile "$tmp\SHA256SUMS" -UseBasicParsing
  $line = Get-Content "$tmp\SHA256SUMS" | Where-Object { $_ -match "\s$([regex]::Escape("$name.zip"))$" } | Select-Object -First 1
  if (-not $line) { throw "the checksum file doesn't list $name.zip" }
  $want = ($line -split '\s+')[0].ToLower()
  # .NET instead of Get-FileHash and Expand-Archive: those load from
  # modules, and Windows PowerShell started from PowerShell 7 (as Claude
  # Code started from a PowerShell 7 terminal runs it) looks for them in
  # PowerShell 7's module folders and doesn't find them.
  $sha = [Security.Cryptography.SHA256]::Create()
  $zip = [IO.File]::OpenRead("$tmp\$name.zip")
  try { $got = -join ($sha.ComputeHash($zip) | ForEach-Object { $_.ToString('x2') }) } finally { $zip.Dispose(); $sha.Dispose() }
  if ($got -ne $want) { throw "the download doesn't match its checksum; nothing was installed" }

  Add-Type -AssemblyName System.IO.Compression.FileSystem
  [IO.Compression.ZipFile]::ExtractToDirectory("$tmp\$name.zip", $tmp)
  $dest = Join-Path $env:LOCALAPPDATA 'Programs\leftoff'
  New-Item -ItemType Directory -Force -Path $dest | Out-Null
  # A running leftoff.exe can't be overwritten, but it can be renamed; old
  # copies still in use are cleaned up on a later run.
  Get-ChildItem "$dest\leftoff.old-*.exe" -ErrorAction SilentlyContinue | Remove-Item -ErrorAction SilentlyContinue
  if (Test-Path "$dest\leftoff.exe") { Move-Item "$dest\leftoff.exe" ("$dest\leftoff.old-" + [guid]::NewGuid() + ".exe") }
  Copy-Item "$tmp\$name\leftoff.exe" "$dest\leftoff.exe"
  # leftoffw.exe never opens a console window; the AI tools start this one.
  Get-ChildItem "$dest\leftoffw.old-*.exe" -ErrorAction SilentlyContinue | Remove-Item -ErrorAction SilentlyContinue
  if (Test-Path "$dest\leftoffw.exe") { Move-Item "$dest\leftoffw.exe" ("$dest\leftoffw.old-" + [guid]::NewGuid() + ".exe") }
  Copy-Item "$tmp\$name\leftoffw.exe" "$dest\leftoffw.exe"
  # leftoff-index.exe reads code into leftoff's code map (versions that have it).
  if (Test-Path "$tmp\$name\leftoff-index.exe") {
    Get-ChildItem "$dest\leftoff-index.old-*.exe" -ErrorAction SilentlyContinue | Remove-Item -ErrorAction SilentlyContinue
    if (Test-Path "$dest\leftoff-index.exe") { Move-Item "$dest\leftoff-index.exe" ("$dest\leftoff-index.old-" + [guid]::NewGuid() + ".exe") }
    Copy-Item "$tmp\$name\leftoff-index.exe" "$dest\leftoff-index.exe"
  }

  $userPath = [string][Environment]::GetEnvironmentVariable('Path', 'User')
  if (-not ($userPath -split ';' | Where-Object { $_ -eq $dest })) {
    $newPath = if ($userPath) { $userPath.TrimEnd(';') + ";$dest" } else { $dest }
    [Environment]::SetEnvironmentVariable('Path', $newPath, 'User')
    $env:Path += ";$dest"
    Say "Added $dest to your PATH (new terminals will find leftoff)."
  }
  Say ("Installed " + (& "$dest\leftoff.exe" version) + " in $dest")
} finally {
  Remove-Item $tmp -Recurse -Force -ErrorAction SilentlyContinue
}
# leftoff is already in its folder: the installer must not copy it again.
$env:LEFTOFF_INSTALL_RELAUNCHED = '1'
if ($plugin) {
  # Memory on this computer, no questions, no other tools touched; the
  # plugin is Claude Code's connection. Windows PowerShell turns a native
  # program's stderr into errors, which 'Stop' would end the script on.
  $ErrorActionPreference = 'Continue'
  $out = & "$dest\leftoff.exe" install -mode local -tools none -yes 2>&1 | Out-String
  if ($LASTEXITCODE -ne 0) { [Console]::Error.WriteLine($out); exit $LASTEXITCODE }
  & "$dest\leftoff.exe" claude-plugin -welcome
  exit $LASTEXITCODE
}
if ($env:LEFTOFF_SKIP_SETUP -ne '1') { & "$dest\leftoff.exe" install }

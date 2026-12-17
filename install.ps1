# Installs or upgrades stremio-cliuwu on Windows:
#
#   irm https://raw.githubusercontent.com/ilovealienz/stremio-cliuwu/main/install.ps1 | iex
#
# $env:STREMIO_CLIUWU_INSTALL_DIR sets the folder (default
# %LOCALAPPDATA%\Programs\stremio-cliuwu) and $env:STREMIO_CLIUWU_VERSION a
# release tag to install instead of the latest.
# Everything is in a function so a cut-off download runs nothing, and it
# throws instead of calling exit, which would close the window under iex.

function Install-StremioCliuwu {
    $ErrorActionPreference = 'Stop'
    # The progress bar slows Invoke-WebRequest down a lot on Windows PowerShell.
    $ProgressPreference = 'SilentlyContinue'
    [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12

    if ($PSVersionTable.Platform -eq 'Unix') { throw 'on Linux and macOS use install.sh' }

    $arch = $env:PROCESSOR_ARCHITEW6432
    if (-not $arch) { $arch = $env:PROCESSOR_ARCHITECTURE }
    # Only an amd64 build exists; Windows 11 on ARM runs it under emulation.
    if ($arch -notin 'AMD64', 'ARM64') { throw "no build for $arch Windows" }

    $name = 'stremio-cliuwu'
    $repo = 'https://github.com/ilovealienz/stremio-cliuwu'
    $asset = "$name-windows-amd64.exe"

    $version = $env:STREMIO_CLIUWU_VERSION
    if (-not $version) { $base = "$repo/releases/latest/download" }
    elseif ($version.StartsWith('v')) { $base = "$repo/releases/download/$version" }
    else { $base = "$repo/releases/download/v$version" }

    $dir = $env:STREMIO_CLIUWU_INSTALL_DIR
    if (-not $dir) { $dir = Join-Path $env:LOCALAPPDATA "Programs\$name" }
    # IsPathRooted lets C:foo and \foo through.
    if ($dir -notmatch '^([A-Za-z]:[\\/]|\\\\)') { throw "the install folder must be a full path, not $dir" }
    $dir = [IO.Path]::GetFullPath($dir).TrimEnd('\', '/')
    $exe = Join-Path $dir "$name.exe"
    $null = New-Item -ItemType Directory -Force -Path $dir

    $tmp = Join-Path ([IO.Path]::GetTempPath()) ([Guid]::NewGuid())
    $null = New-Item -ItemType Directory -Path $tmp
    try {
        $sums = Join-Path $tmp 'checksums.txt'
        try { Invoke-WebRequest -UseBasicParsing -Uri "$base/checksums.txt" -OutFile $sums }
        catch { throw "couldn't download $base/checksums.txt ($($_.Exception.Message))" }

        $want = $null
        foreach ($line in Get-Content -LiteralPath $sums) {
            $f = $line -split '\s+', 2
            if ($f.Count -eq 2 -and ($f[1] -eq $asset -or $f[1] -eq "*$asset")) { $want = $f[0]; break }
        }
        if ($want -notmatch '^[0-9a-f]{64}$') { throw "checksums.txt has no entry for $asset" }

        if ((Test-Path -LiteralPath $exe) -and (Get-FileHash -LiteralPath $exe -Algorithm SHA256).Hash -eq $want) {
            if ($version) { Write-Host "$exe is already $version." } else { Write-Host "$exe is already up to date." }
        }
        else {
            Write-Host "Downloading $asset..."
            $new = Join-Path $tmp $asset
            try { Invoke-WebRequest -UseBasicParsing -Uri "$base/$asset" -OutFile $new }
            catch { throw "couldn't download $base/$asset ($($_.Exception.Message))" }
            $got = (Get-FileHash -LiteralPath $new -Algorithm SHA256).Hash.ToLower()
            if ($got -ne $want) { throw "checksum mismatch for $asset (expected $want, got $got)" }

            # A running exe can't be overwritten, but it can be renamed out of the way.
            $old = "$exe.old"
            Remove-Item -LiteralPath $old -Force -ErrorAction SilentlyContinue
            if (Test-Path -LiteralPath $exe) {
                try { Move-Item -LiteralPath $exe -Destination $old -Force }
                catch { throw "couldn't replace $exe; close $name and run this again" }
            }
            try { Move-Item -LiteralPath $new -Destination $exe }
            catch {
                if (Test-Path -LiteralPath $old) { Move-Item -LiteralPath $old -Destination $exe -Force }
                throw
            }
            Remove-Item -LiteralPath $old -Force -ErrorAction SilentlyContinue
            $v = $name
            try { $v = & $exe --version } catch { Write-Host "Couldn't run ${exe}: $($_.Exception.Message)" }
            Write-Host "Installed $v to $exe."
        }
    }
    finally {
        Remove-Item -LiteralPath $tmp -Recurse -Force -ErrorAction SilentlyContinue
    }

    # Read and write the raw value so entries like %USERPROFILE%\bin stay unexpanded.
    $key = [Microsoft.Win32.Registry]::CurrentUser.OpenSubKey('Environment', $true)
    try {
        $userPath = $key.GetValue('Path', '', 'DoNotExpandEnvironmentNames')
        $entries = $userPath -split ';' | ForEach-Object { [Environment]::ExpandEnvironmentVariables($_).TrimEnd('\', '/') }
        if ($entries -notcontains $dir) {
            $value = if ($userPath) { "$($userPath.TrimEnd(';'));$dir" } else { $dir }
            $key.SetValue('Path', $value, 'ExpandString')
            # Setting any user variable this way tells Explorer to reload them.
            $dummy = "$name-$([Guid]::NewGuid())"
            [Environment]::SetEnvironmentVariable($dummy, '1', 'User')
            [Environment]::SetEnvironmentVariable($dummy, $null, 'User')
            $env:Path = "$($env:Path.TrimEnd(';'));$dir"
            Write-Host "Added $dir to PATH (new terminals only)."
        }
    }
    finally { $key.Dispose() }

    # A console exe opened from the Start menu gets its own terminal window.
    try {
        $lnk = Join-Path ([Environment]::GetFolderPath('Programs')) "$name.lnk"
        $sc = (New-Object -ComObject WScript.Shell).CreateShortcut($lnk)
        $sc.TargetPath = $exe
        $sc.WorkingDirectory = $env:USERPROFILE
        $sc.Save()
    }
    catch { Write-Host "Couldn't add the Start menu shortcut: $($_.Exception.Message)" }

    $found = Get-Command $name -CommandType Application -ErrorAction SilentlyContinue | Select-Object -First 1
    if ($found -and $found.Source -ne $exe) {
        Write-Host "Note: running $name starts $($found.Source)."
    }

    function Find-Mpv {
        if (Get-Command mpv, mpvnet -CommandType Application -ErrorAction SilentlyContinue) { return $true }
        foreach ($base in $env:ProgramFiles, ${env:ProgramFiles(x86)}, $env:LOCALAPPDATA) {
            if (-not $base) { continue }
            foreach ($p in 'mpv\mpv.exe', 'MPV Player\mpv.exe', 'mpv.net\mpvnet.exe') {
                if (Test-Path -LiteralPath (Join-Path $base $p)) { return $true }
            }
        }
        return $false
    }

    if (-not (Find-Mpv)) {
        Write-Host ''
        Write-Host 'mpv not found. Install it with:'
        Write-Host '  winget install shinchiro.mpv'
    }
}

Install-StremioCliuwu

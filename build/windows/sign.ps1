# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.
#
# Signs the Windows executables in the release zips with the project's Certum
# Open Source Code Signing certificate (docs/code-signing-policy.md). The
# private key stays in Certum's SimplySign cloud: SimplySign Desktop, once
# logged in, offers it to Windows like a smart card, and signtool signs
# through it. The release workflow runs this on a GitHub Windows runner in the
# job "windows-sign" (environment "release"):
#
#   pwsh build/windows/sign.ps1 signed/yacm-1.3.2-windows-x64.zip ...
#
# Each zip is unpacked, every .exe in it is signed and timestamped, its
# SHA256SUMS.txt is written again, and it is packed again under the same name
# with the same files. From the environment:
#   CERTUM_EMAIL       the SimplySign login
#   CERTUM_TOTP        the otpauth:// line of the SimplySign token (a secret)
#   CERTUM_THUMBPRINT  the SHA-1 thumbprint of the signing certificate
# SimplySign Desktop has no command line for logging in, so this pastes the
# e-mail and a code made from CERTUM_TOTP into its login window: the runner
# needs a desktop, as GitHub's Windows runners have.
#
#   pwsh build/windows/sign.ps1 -SelfTest
# checks the parts that need no Certum account (CI runs it on Windows).

[CmdletBinding()]
param(
	[switch]$SelfTest,
	[Parameter(ValueFromRemainingArguments = $true)][string[]]$Zip
)

$ErrorActionPreference = 'Stop'
# signtool's exit code is checked here, so a failure can be tried again.
$PSNativeCommandUseErrorActionPreference = $false
Set-StrictMode -Version 3.0
Add-Type -AssemblyName System.IO.Compression, System.IO.Compression.FileSystem

# SimplySign Desktop for Windows (x64, English) as listed in winget
# (Certum.SmartSignSimplySignDesktop). A newer version needs both lines.
$SimplySignMsi = 'https://www.files.certum.eu/software/SimplySignDesktop/Windows/9.4.7.95/SimplySignDesktop-9.4.7.95-64-bit-en.msi'
$SimplySignSha256 = 'D6A6C633514D72840BC50FC065DAE0A43C1F9C5910677E5845DDC92C2038804B'
$TimestampUrl = 'http://time.certum.pl'
# Refused logins can lock the SimplySign account, so only a few tries.
$MaxLogins = 3

# --- TOTP (RFC 6238) from an otpauth:// line ---

function ConvertFrom-Base32([string]$Text) {
	$alphabet = 'ABCDEFGHIJKLMNOPQRSTUVWXYZ234567'
	$bytes = [System.Collections.Generic.List[byte]]::new()
	$buffer = 0
	$bits = 0
	foreach ($c in $Text.ToUpperInvariant().Replace(' ', '').TrimEnd('=').ToCharArray()) {
		$v = $alphabet.IndexOf($c)
		if ($v -lt 0) { throw 'the TOTP secret is not Base32' }
		$buffer = (($buffer -shl 5) -bor $v) -band 0xFFFF
		$bits += 5
		if ($bits -ge 8) {
			$bits -= 8
			$bytes.Add([byte](($buffer -shr $bits) -band 0xFF))
		}
	}
	return , $bytes.ToArray()
}

function Read-Otpauth([string]$Line) {
	if ($Line -notmatch '^otpauth://totp/') { throw 'CERTUM_TOTP is not an otpauth://totp/ line' }
	$query = @{}
	$at = $Line.IndexOf('?')
	if ($at -ge 0) {
		foreach ($part in ($Line.Substring($at + 1) -split '&')) {
			$kv = $part -split '=', 2
			if ($kv.Count -eq 2) { $query[$kv[0].ToLowerInvariant()] = [Uri]::UnescapeDataString($kv[1]) }
		}
	}
	if (-not $query.ContainsKey('secret')) { throw 'CERTUM_TOTP has no secret' }
	$algorithm = 'SHA1'
	if ($query.ContainsKey('algorithm')) { $algorithm = $query['algorithm'].ToUpperInvariant() }
	if ($algorithm -notin 'SHA1', 'SHA256', 'SHA512') { throw "CERTUM_TOTP: the algorithm $algorithm is not supported" }
	$digits = 6
	if ($query.ContainsKey('digits')) { $digits = [int]$query['digits'] }
	$period = 30
	if ($query.ContainsKey('period')) { $period = [int]$query['period'] }
	$key = ConvertFrom-Base32 $query['secret']
	return [pscustomobject]@{ Key = $key; Digits = $digits; Period = $period; Algorithm = $algorithm }
}

function Get-Totp($Token, [long]$UnixTime) {
	[long]$counter = [math]::Floor($UnixTime / $Token.Period)
	$message = [BitConverter]::GetBytes($counter)
	if ([BitConverter]::IsLittleEndian) { [Array]::Reverse($message) }
	$hmac = switch ($Token.Algorithm) {
		'SHA1' { [System.Security.Cryptography.HMACSHA1]::new([byte[]]$Token.Key) }
		'SHA256' { [System.Security.Cryptography.HMACSHA256]::new([byte[]]$Token.Key) }
		'SHA512' { [System.Security.Cryptography.HMACSHA512]::new([byte[]]$Token.Key) }
	}
	try { $hash = $hmac.ComputeHash($message) } finally { $hmac.Dispose() }
	$o = $hash[$hash.Length - 1] -band 0x0F
	$binary = ((([int]$hash[$o]) -band 0x7F) -shl 24) -bor (([int]$hash[$o + 1]) -shl 16) -bor (([int]$hash[$o + 2]) -shl 8) -bor ([int]$hash[$o + 3])
	$code = $binary % [int][math]::Pow(10, $Token.Digits)
	return $code.ToString().PadLeft($Token.Digits, '0')
}

# A code from early in its period (it must still be valid when SimplySign
# checks it) and from a period after $After: a period in which a code was
# refused does not take another one.
function Get-FreshCode($Token, [long]$After = 0) {
	while ($true) {
		$now = [DateTimeOffset]::UtcNow.ToUnixTimeSeconds()
		[long]$period = [math]::Floor($now / $Token.Period)
		$left = $Token.Period - ($now % $Token.Period)
		if ($period -gt $After -and $left -ge 20) {
			return [pscustomobject]@{ Code = (Get-Totp $Token $now); Period = $period }
		}
		Start-Sleep -Seconds ($left + 1)
	}
}

# --- Zips ---

function Get-ZipFiles([string]$Path) {
	$z = [System.IO.Compression.ZipFile]::OpenRead($Path)
	try {
		return @($z.Entries | Where-Object { -not $_.FullName.EndsWith('/') } | ForEach-Object { $_.FullName } | Sort-Object)
	} finally {
		$z.Dispose()
	}
}

# SHA256SUMS.txt (sha256sum's format, as build/package.sh writes it) again
# for the files it lists.
function Update-Sums([string]$Dir) {
	$sums = Join-Path $Dir 'SHA256SUMS.txt'
	if (-not (Test-Path -LiteralPath $sums)) { return }
	$lines = foreach ($line in [IO.File]::ReadAllLines($sums)) {
		if ($line -eq '') { continue }
		if ($line -notmatch '^[0-9a-f]{64}  (.+)$') { throw "unexpected line in ${sums}: $line" }
		$name = $Matches[1]
		$hash = (Get-FileHash -LiteralPath (Join-Path $Dir $name) -Algorithm SHA256).Hash.ToLowerInvariant()
		"$hash  $name"
	}
	[IO.File]::WriteAllText($sums, ((@($lines) -join "`n") + "`n"), [Text.UTF8Encoding]::new($false))
}

# Unpacks the zip (one folder, as build/package.sh makes it), runs $SignFile
# on every .exe, writes SHA256SUMS.txt again and packs the zip again; its
# list of files must not change.
function Invoke-SignZip([string]$Path, [scriptblock]$SignFile) {
	$Path = (Resolve-Path -LiteralPath $Path).Path
	$before = Get-ZipFiles $Path
	$work = Join-Path ([IO.Path]::GetTempPath()) ('yacm-sign-' + [guid]::NewGuid())
	[System.IO.Compression.ZipFile]::ExtractToDirectory($Path, $work)
	try {
		$tops = @(Get-ChildItem -LiteralPath $work)
		if ($tops.Count -ne 1 -or -not $tops[0].PSIsContainer) { throw "$Path does not hold exactly one folder" }
		$top = $tops[0].FullName
		$exes = @(Get-ChildItem -LiteralPath $top -Filter '*.exe' -File -Recurse)
		if ($exes.Count -eq 0) { throw "there is no .exe in $Path" }
		foreach ($exe in $exes) { & $SignFile $exe.FullName }
		Update-Sums $top
		Remove-Item -LiteralPath $Path
		[System.IO.Compression.ZipFile]::CreateFromDirectory($top, $Path, [System.IO.Compression.CompressionLevel]::Optimal, $true)
	} finally {
		Remove-Item -LiteralPath $work -Recurse -Force -ErrorAction SilentlyContinue
	}
	$after = Get-ZipFiles $Path
	if (($before -join "`n") -ne ($after -join "`n")) {
		throw "$Path has other files after signing: $($after -join ', ') instead of $($before -join ', ')"
	}
}

# --- SimplySign Desktop ---

Add-Type -TypeDefinition @'
using System;
using System.Collections.Generic;
using System.Runtime.InteropServices;
using System.Text;

public static class YacmWindows {
	private delegate bool EnumProc(IntPtr hWnd, IntPtr lParam);
	[DllImport("user32.dll")] private static extern bool EnumWindows(EnumProc proc, IntPtr lParam);
	[DllImport("user32.dll")] private static extern uint GetWindowThreadProcessId(IntPtr hWnd, out uint pid);
	[DllImport("user32.dll")] private static extern bool IsWindowVisible(IntPtr hWnd);
	[DllImport("user32.dll", CharSet = CharSet.Unicode)] private static extern int GetWindowTextW(IntPtr hWnd, StringBuilder text, int count);
	[DllImport("user32.dll")] private static extern bool GetWindowRect(IntPtr hWnd, out Rect rect);
	[DllImport("user32.dll")] public static extern bool SetForegroundWindow(IntPtr hWnd);
	[DllImport("user32.dll")] public static extern IntPtr GetForegroundWindow();

	[StructLayout(LayoutKind.Sequential)]
	private struct Rect { public int Left, Top, Right, Bottom; }

	public static string Title(IntPtr h) {
		var s = new StringBuilder(256);
		GetWindowTextW(h, s, s.Capacity);
		return s.ToString();
	}
	public static long Area(IntPtr h) {
		Rect r;
		return GetWindowRect(h, out r) ? (long)(r.Right - r.Left) * (r.Bottom - r.Top) : 0;
	}
	public static string Size(IntPtr h) {
		Rect r;
		return GetWindowRect(h, out r) ? (r.Right - r.Left) + "x" + (r.Bottom - r.Top) : "?";
	}
	public static bool Visible(IntPtr h) { return IsWindowVisible(h); }
	// The visible windows with a title of the process.
	public static IntPtr[] Of(int pid) {
		var found = new List<IntPtr>();
		EnumWindows((h, l) => {
			uint p;
			GetWindowThreadProcessId(h, out p);
			if (p == (uint)pid && IsWindowVisible(h) && Title(h).Length > 0) found.Add(h);
			return true;
		}, IntPtr.Zero);
		return found.ToArray();
	}
}
'@

function Get-SimplySignWindows {
	$all = @()
	foreach ($p in @(Get-Process -Name 'SimplySign*' -ErrorAction SilentlyContinue)) { $all += [YacmWindows]::Of($p.Id) }
	return $all
}

function Write-Windows([string]$When) {
	$w = @(Get-SimplySignWindows)
	Write-Host "SimplySign windows ${When}: $($w.Count)"
	foreach ($h in $w) { Write-Host "  '$([YacmWindows]::Title($h))' $([YacmWindows]::Size($h))" }
}

function Set-Focus([IntPtr]$Window) {
	for ($i = 0; $i -lt 10; $i++) {
		[void][YacmWindows]::SetForegroundWindow($Window)
		Start-Sleep -Milliseconds 300
		if ([YacmWindows]::GetForegroundWindow() -eq $Window) { return $true }
	}
	return $false
}

# Pastes into the focused field (typed keys can get lost in its fields),
# replacing what is there.
function Send-Paste([string]$Text) {
	Set-Clipboard -Value $Text
	$script:Shell.SendKeys('^a'); Start-Sleep -Milliseconds 150
	$script:Shell.SendKeys('{DEL}'); Start-Sleep -Milliseconds 150
	$script:Shell.SendKeys('^v'); Start-Sleep -Milliseconds 300
	Set-Clipboard -Value ' '
}

# Closes message boxes over the login window: "New version" (Yes/No, and
# never Yes, which starts a download) or a refused login (OK). Alt+N is No;
# Tab and Space press No, or OK when it is the only button; Esc last.
function Close-Messages([IntPtr]$Login) {
	$closed = $false
	foreach ($keys in '%n', '{TAB} ', '{ESC}') {
		$messages = @(Get-SimplySignWindows | Where-Object { $_ -ne $Login })
		if ($messages.Count -eq 0) { break }
		$m = $messages[0]
		Write-Host "SimplySign message '$([YacmWindows]::Title($m))' $([YacmWindows]::Size($m)): $keys"
		[void](Set-Focus $m)
		$script:Shell.SendKeys($keys)
		Start-Sleep -Milliseconds 800
		$closed = $true
	}
	if (@(Get-SimplySignWindows | Where-Object { $_ -ne $Login }).Count -gt 0) {
		Write-Windows 'still open'
		throw 'a SimplySign message did not close'
	}
	return $closed
}

function Install-SimplySign {
	$temp = [IO.Path]::GetTempPath()
	$msi = Join-Path $temp 'SimplySignDesktop.msi'
	Invoke-WebRequest -Uri $SimplySignMsi -OutFile $msi -UseBasicParsing
	$hash = (Get-FileHash -LiteralPath $msi -Algorithm SHA256).Hash
	if ($hash -ne $SimplySignSha256) { throw "SimplySign Desktop installer: SHA-256 $hash, expected $SimplySignSha256" }
	$log = Join-Path $temp 'simplysign-install.log'
	$p = Start-Process -FilePath 'msiexec.exe' -ArgumentList "/i `"$msi`" /qn /norestart /l*v `"$log`"" -Wait -PassThru
	if ($p.ExitCode -notin 0, 3010) {
		Get-Content -LiteralPath $log -Tail 40 | Out-Host
		throw "SimplySign Desktop did not install (msiexec $($p.ExitCode))"
	}
	# For a login without anyone there: the login window opens on start, in
	# English, and the certificate stays registered while connected.
	$key = 'HKCU:\Software\Certum\SimplySign'
	if (-not (Test-Path $key)) { New-Item -Path $key -Force | Out-Null }
	$settings = [ordered]@{
		ShowLoginDialogOnStart = 1; ShowLoginDialogOnAppRequest = 1; RememberLastUserName = 1; Autostart = 0
		UnregisterCertificatesOnDisconnect = 0; RememberPINinCSP = 1; ForgetPINinCSPonDisconnect = 1; LangID = 9
	}
	foreach ($name in $settings.Keys) {
		New-ItemProperty -Path $key -Name $name -Value $settings[$name] -PropertyType DWord -Force | Out-Null
	}
	$exe = Get-ChildItem -Path (Join-Path $env:ProgramFiles 'Certum') -Recurse -Filter 'SimplySignDesktop.exe' -ErrorAction SilentlyContinue | Select-Object -First 1
	if (-not $exe) { throw 'SimplySignDesktop.exe is not in Program Files\Certum' }
	Write-Host "SimplySign Desktop installed: $($exe.FullName) $($exe.VersionInfo.FileVersion)"
	return $exe.FullName
}

# Logs in to SimplySign and waits until Windows has the certificate.
function Connect-SimplySign([string]$Exe) {
	$token = Read-Otpauth $env:CERTUM_TOTP
	Write-Host "SimplySign token: $($token.Algorithm), $($token.Digits) digits, $($token.Period) s"
	$certPath = "Cert:\CurrentUser\My\$script:Thumbprint"
	$script:Shell = New-Object -ComObject WScript.Shell
	Start-Process -FilePath $Exe | Out-Null

	$deadline = (Get-Date).AddSeconds(90)
	do {
		Start-Sleep -Seconds 1
		$windows = @(Get-SimplySignWindows)
	} until ($windows.Count -gt 0 -or (Get-Date) -gt $deadline)
	if ($windows.Count -eq 0) { throw 'SimplySign Desktop opened no window' }
	# Time for the version check to show its message, if there is one.
	Start-Sleep -Seconds 5
	Write-Windows 'after start'
	$login = @(Get-SimplySignWindows) | Sort-Object { [YacmWindows]::Area($_) } | Select-Object -Last 1
	[void](Close-Messages $login)

	$last = 0
	for ($attempt = 1; $attempt -le $MaxLogins; $attempt++) {
		$fresh = Get-FreshCode $token $last
		if (-not (Set-Focus $login)) { throw 'the SimplySign login window does not come to the front' }
		Start-Sleep -Milliseconds 300
		# First the e-mail, then the code; after a refusal the e-mail is still
		# there and the empty code field has the focus.
		if ($attempt -eq 1) {
			Send-Paste $env:CERTUM_EMAIL
			$script:Shell.SendKeys('{TAB}')
			Start-Sleep -Milliseconds 300
		}
		Send-Paste $fresh.Code
		$script:Shell.SendKeys('{ENTER}')
		$last = $fresh.Period
		Write-Host "SimplySign login $attempt of $MaxLogins sent"

		# The certificate, or a message over the login window that is still open.
		$until = (Get-Date).AddSeconds(90)
		$refused = $false
		while ((Get-Date) -lt $until) {
			Start-Sleep -Seconds 2
			if (Test-Path -LiteralPath $certPath) {
				$cert = Get-Item -LiteralPath $certPath
				Write-Host "Certificate ready: $($cert.Subject), valid until $($cert.NotAfter), private key: $($cert.HasPrivateKey)"
				return
			}
			if ([YacmWindows]::Visible($login) -and @(Get-SimplySignWindows | Where-Object { $_ -ne $login }).Count -gt 0) {
				Write-Windows 'after the login'
				[void](Close-Messages $login)
				$refused = $true
				break
			}
		}
		if (-not $refused) {
			Write-Windows 'without the certificate'
			throw "the certificate $script:Thumbprint did not appear after the login"
		}
	}
	throw "SimplySign refused the login $MaxLogins times: check CERTUM_EMAIL and CERTUM_TOTP"
}

# --- Signing ---

function Invoke-Sign([string]$File) {
	$description = 'YACM'
	if ((Split-Path -Leaf $File) -ne 'YACM.exe') { $description = 'YACM demo device' }
	for ($i = 1; $true; $i++) {
		& $script:SignTool sign /sha1 $script:Thumbprint /fd SHA256 /tr $TimestampUrl /td SHA256 /d $description /du 'https://yacm.app' $File
		if ($LASTEXITCODE -eq 0) { break }
		if ($i -ge 3) { throw "signtool could not sign $File" }
		Write-Host "signtool failed (the timestamp server, say); again in 15 s"
		Start-Sleep -Seconds 15
	}
	& $script:SignTool verify /pa $File
	if ($LASTEXITCODE -ne 0) { throw "the signature of $File does not verify" }
	$sig = Get-AuthenticodeSignature -LiteralPath $File
	if ($sig.Status -ne 'Valid') { throw "${File}: the signature is $($sig.Status)" }
	if ($sig.SignerCertificate.Thumbprint -ne $script:Thumbprint) { throw "$File is signed by $($sig.SignerCertificate.Thumbprint), not by $script:Thumbprint" }
	if (-not $sig.TimeStamperCertificate) { throw "$File has no timestamp" }
	Write-Host "Signed $File by $($sig.SignerCertificate.Subject), timestamp by $($sig.TimeStamperCertificate.Subject)"
}

# --- Self-test ---

function Test-Self {
	# RFC 6238, appendix B.
	$keys = @{
		SHA1 = '12345678901234567890'
		SHA256 = '12345678901234567890123456789012'
		SHA512 = '1234567890123456789012345678901234567890123456789012345678901234'
	}
	$vectors = @(
		@(59, '94287082', '46119246', '90693936'),
		@(1111111109, '07081804', '68084774', '25091201'),
		@(1111111111, '14050471', '67062674', '99943326'),
		@(1234567890, '89005924', '91819424', '93441116'),
		@(2000000000, '69279037', '90698825', '38618901'),
		@(20000000000, '65353130', '77737706', '47863826')
	)
	foreach ($v in $vectors) {
		$i = 1
		foreach ($alg in 'SHA1', 'SHA256', 'SHA512') {
			$t = [pscustomobject]@{ Key = [Text.Encoding]::ASCII.GetBytes($keys[$alg]); Digits = 8; Period = 30; Algorithm = $alg }
			$got = Get-Totp $t $v[0]
			if ($got -ne $v[$i]) { throw "TOTP $alg at $($v[0]): $got, expected $($v[$i])" }
			$i++
		}
	}
	$t = Read-Otpauth 'otpauth://totp/Test:someone%40example.com?secret=GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ&issuer=Test'
	if ([Text.Encoding]::ASCII.GetString($t.Key) -ne '12345678901234567890' -or $t.Digits -ne 6 -or $t.Period -ne 30 -or $t.Algorithm -ne 'SHA1') {
		throw 'otpauth: the defaults are wrong'
	}
	if ((Get-Totp $t 59) -ne '287082') { throw 'otpauth: wrong code' }
	$t = Read-Otpauth 'otpauth://totp/x?secret=gezdgnbvgy3tqojqgezdgnbvgy3tqojqgezdgnbvgy3tqojqgeza&algorithm=sha256&digits=8&period=60'
	if ($t.Key.Length -ne 32 -or $t.Algorithm -ne 'SHA256' -or $t.Digits -ne 8 -or $t.Period -ne 60) { throw 'otpauth: the parameters are wrong' }
	$fresh = Get-FreshCode ([pscustomobject]@{ Key = $t.Key; Digits = 6; Period = 30; Algorithm = 'SHA1' })
	if ($fresh.Code -notmatch '^\d{6}$') { throw "fresh code: $($fresh.Code)" }

	# A zip as build/package.sh makes it, "signed" by a stand-in.
	$dir = Join-Path ([IO.Path]::GetTempPath()) ('yacm-sign-test-' + [guid]::NewGuid())
	$top = Join-Path $dir 'yacm-0.0.0-windows-x64'
	New-Item -ItemType Directory -Path $top -Force | Out-Null
	try {
		Set-Content -LiteralPath (Join-Path $top 'YACM.exe') -Value 'a program' -NoNewline
		Set-Content -LiteralPath (Join-Path $top 'README.md') -Value 'readme'
		$h = (Get-FileHash -LiteralPath (Join-Path $top 'YACM.exe') -Algorithm SHA256).Hash.ToLowerInvariant()
		[IO.File]::WriteAllText((Join-Path $top 'SHA256SUMS.txt'), "$h  YACM.exe`n")
		$zip = Join-Path $dir 'test.zip'
		[System.IO.Compression.ZipFile]::CreateFromDirectory($top, $zip, [System.IO.Compression.CompressionLevel]::Optimal, $true)
		Invoke-SignZip $zip { param($f) Add-Content -LiteralPath $f -Value ', signed' -NoNewline }
		$names = Get-ZipFiles $zip
		$want = @('yacm-0.0.0-windows-x64/README.md', 'yacm-0.0.0-windows-x64/SHA256SUMS.txt', 'yacm-0.0.0-windows-x64/YACM.exe')
		if (($names -join '|') -ne ($want -join '|')) { throw "zip entries: $($names -join ', ')" }
		$check = Join-Path $dir 'check'
		[System.IO.Compression.ZipFile]::ExtractToDirectory($zip, $check)
		$exe = Join-Path $check 'yacm-0.0.0-windows-x64\YACM.exe'
		if ((Get-Content -LiteralPath $exe -Raw) -ne 'a program, signed') { throw 'the stand-in did not sign' }
		$sum = (Get-FileHash -LiteralPath $exe -Algorithm SHA256).Hash.ToLowerInvariant() + "  YACM.exe`n"
		if ([IO.File]::ReadAllText((Join-Path $check 'yacm-0.0.0-windows-x64\SHA256SUMS.txt')) -ne $sum) { throw 'SHA256SUMS.txt was not written again' }
	} finally {
		Remove-Item -LiteralPath $dir -Recurse -Force -ErrorAction SilentlyContinue
	}
	Write-Host 'sign.ps1 self-test passed'
}

# --- Main ---

if ($SelfTest) {
	Test-Self
	exit 0
}
if (-not $Zip) { throw 'usage: sign.ps1 ZIP... (or -SelfTest)' }
foreach ($name in 'CERTUM_EMAIL', 'CERTUM_TOTP', 'CERTUM_THUMBPRINT') {
	if (-not [Environment]::GetEnvironmentVariable($name)) { throw "$name is not set" }
}
$script:Thumbprint = $env:CERTUM_THUMBPRINT.Replace(' ', '').ToUpperInvariant()
$script:SignTool = Get-ChildItem 'C:\Program Files (x86)\Windows Kits\10\bin\10.*\x64\signtool.exe' |
	Sort-Object { [version]$_.Directory.Parent.Name } | Select-Object -Last 1 -ExpandProperty FullName
if (-not $script:SignTool) { throw 'signtool.exe is not installed (Windows SDK)' }

$exe = Install-SimplySign
try {
	Connect-SimplySign $exe
	foreach ($z in $Zip) {
		Write-Host "== $z"
		Invoke-SignZip $z { param($f) Invoke-Sign $f }
	}
} finally {
	Get-Process -Name 'SimplySign*' -ErrorAction SilentlyContinue | Stop-Process -Force -ErrorAction SilentlyContinue
	Set-Clipboard -Value ' ' -ErrorAction SilentlyContinue
}

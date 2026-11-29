# Builds the Android app with the SDK's own tools: no Gradle, no downloads.
#   powershell -File android\build.ps1
# The result is web\mediator-backup.apk, which the server offers for download.
$ErrorActionPreference = 'Stop'
$here = $PSScriptRoot
$root = Split-Path $here
$sdk = if ($env:ANDROID_HOME) { $env:ANDROID_HOME } else { "$env:LOCALAPPDATA\Android\Sdk" }
$jdk = if ($env:JAVA_HOME) { $env:JAVA_HOME } else { throw 'Set JAVA_HOME to a Java 17 JDK' }
$env:JAVA_HOME = $jdk
$tools = "$sdk\build-tools\36.0.0"
$platform = "$sdk\platforms\android-34\android.jar"
$out = Join-Path $env:TEMP 'mediator-apk'

function Invoke-Tool([string]$tool, [string[]]$arguments) {
    & $tool @arguments
    if ($LASTEXITCODE -ne 0) { throw "$([IO.Path]::GetFileName($tool)) failed" }
}

if (Test-Path $out) { Remove-Item -Recurse -Force $out }
New-Item -ItemType Directory -Force "$out\gen", "$out\classes", "$out\dex" | Out-Null

Invoke-Tool "$tools\aapt2.exe" @('compile', '--dir', "$here\res", '-o', "$out\res.zip")
Invoke-Tool "$tools\aapt2.exe" @('link', '-o', "$out\unsigned.apk", '--manifest', "$here\AndroidManifest.xml",
    '-I', $platform, '--java', "$out\gen", '--min-sdk-version', '29', '--target-sdk-version', '33',
    '--version-code', '4', '--version-name', '1.3', "$out\res.zip")

$sources = @(Get-ChildItem -Recurse -Filter *.java "$here\src", "$out\gen" | ForEach-Object FullName)
Invoke-Tool "$jdk\bin\javac.exe" (@('-nowarn', '-encoding', 'UTF-8', '-source', '11', '-target', '11',
    '-classpath', $platform, '-d', "$out\classes") + $sources)
Invoke-Tool "$jdk\bin\jar.exe" @('cf', "$out\classes.jar", '-C', "$out\classes", '.')
Invoke-Tool "$tools\d8.bat" @('--release', '--min-api', '29', '--lib', $platform, '--output', "$out\dex", "$out\classes.jar")
Invoke-Tool "$jdk\bin\jar.exe" @('uf', "$out\unsigned.apk", '-C', "$out\dex", 'classes.dex')
Invoke-Tool "$tools\zipalign.exe" @('-f', '-p', '4', "$out\unsigned.apk", "$out\aligned.apk")

# Every update must be signed with the same key, so it is made once and kept
# outside the project. Back it up: without it the app must be reinstalled.
$keys = "$env:USERPROFILE\.mediator"
$store = "$keys\android.keystore"
$secret = "$keys\android.password"
if (-not (Test-Path $store)) {
    New-Item -ItemType Directory -Force $keys | Out-Null
    $bytes = New-Object byte[] 24
    [Security.Cryptography.RandomNumberGenerator]::Create().GetBytes($bytes)
    [IO.File]::WriteAllText($secret, [Convert]::ToBase64String($bytes))
    Invoke-Tool "$jdk\bin\keytool.exe" @('-genkeypair', '-keystore', $store, '-storepass:file', $secret,
        '-alias', 'mediator', '-keyalg', 'RSA', '-keysize', '3072', '-validity', '10000', '-dname', 'CN=MEDIA-TOR')
}
Invoke-Tool "$tools\apksigner.bat" @('sign', '--ks', $store, '--ks-pass', "file:$secret", '--ks-key-alias', 'mediator',
    '--out', "$root\web\mediator-backup.apk", "$out\aligned.apk")
Invoke-Tool "$tools\apksigner.bat" @('verify', "$root\web\mediator-backup.apk")
Remove-Item -Force "$root\web\mediator-backup.apk.idsig" -ErrorAction SilentlyContinue
Remove-Item -Recurse -Force $out
Get-Item "$root\web\mediator-backup.apk" | Select-Object Name, Length

# Captures real OBS Enhanced Broadcasting output locally, without Twitch.
#
# Uses the portable OBS under .local/obs/portable (never the installed OBS or
# its configuration), a throwaway "LSRTest" profile/scene collection, the
# encoder configuration in examples/obs/twitch-eb-1440p60-hevc.json (as
# returned by Twitch for the owner's account) and a local recorder.
#
# Test content (synthetic, generated with FFmpeg):
#   - moving 1440p60 test pattern with a white flash at every whole second
#   - live track (mixer 1): 440 Hz tone + 1 kHz beep at every whole second
#   - VOD track  (mixer 2): 880 Hz tone + 1 kHz beep at every whole second
# No desktop audio or microphone sources are created.
#
#   scripts/obs-capture.ps1 [-Seconds 20] [-Name capture]
param(
    [int]$Seconds = 20,
    [string]$Name = 'capture',
    [string]$Override = 'examples/obs/twitch-eb-1440p60-hevc.json',
    [string]$Ffmpeg = 'ffmpeg',
    # 'live' = stand-in for the streamer's scene; 'fallback' = a distinct
    # "be right back" style clip with its own tones, for splice tests.
    [ValidateSet('live', 'fallback', 'black')][string]$Variant = 'live',
    # Relay mode: OBS uses the real "Twitch" service (server Auto) with the
    # relay key and --config-url, exactly like the intended production setup.
    # The relay (and whatever it publishes to) must already be running; no
    # local recorder is started and OBS streams for -Seconds.
    [string]$RelayConfigUrl = '',
    [string]$RelayKeyFile = ''
)
$relayMode = $RelayConfigUrl -ne ''
if ($relayMode -and -not ($RelayConfigUrl -match '^http://(127\.0\.0\.1|localhost)[:/]')) {
    throw 'relay mode is restricted to a loopback --config-url'
}
$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $PSScriptRoot
Set-Location $root
$obsRoot = Join-Path $root '.local/obs/portable'
$obsExe = Join-Path $obsRoot 'bin/64bit/obs64.exe'
if (-not (Test-Path $obsExe)) { throw 'portable OBS not found under .local/obs/portable' }
if (-not (Test-Path (Join-Path $obsRoot 'portable_mode.txt'))) { throw 'portable_mode.txt missing: refusing to run OBS non-portably' }
$mediaDir = Join-Path $root '.local/obs/media'
$capDir = Join-Path $root '.local/captures'
New-Item -ItemType Directory -Force -Path $mediaDir, $capDir | Out-Null

# --- 1. Synthetic test media -------------------------------------------------
$v = @{
    live     = @{ Pattern = 'testsrc2'; Live = 440; Vod = 880 }
    fallback = @{ Pattern = 'testsrc'; Live = 330; Vod = 660 }
}[$Variant]
# 'black': an EMPTY scene (black video) with no audio sources (silent tracks):
# no pattern, no flashes, no tones. Used for the first Twitch tests, so that
# if one were ever seen by viewers it would be a black screen with no sound.
$black = ($Variant -eq 'black')
$videoFile = Join-Path $mediaDir "pattern-$Variant.mkv"
$vodFile = Join-Path $mediaDir "tone-vod-$Variant.mka"
$utf8 = New-Object System.Text.UTF8Encoding($false)
# Filter graphs go through script files: no shell quoting involved.
$beep = 'if(lt(mod(t,1),0.05),0.5*sin(2*PI*1000*t),0)'
function Tone($hz) { "0.25*sin(2*PI*$hz*t)+$beep" }
function Invoke-Ffmpeg([string[]]$ffArgs, [string]$what) {
    # Start-Process -Wait: some FFmpeg installs are shims that PowerShell would
    # otherwise launch asynchronously without an exit code.
    $p = Start-Process -FilePath $Ffmpeg -ArgumentList $ffArgs -Wait -PassThru -NoNewWindow
    if ($p.ExitCode -ne 0) { throw "ffmpeg failed ($what)" }
}
if (-not $black -and -not (Test-Path $videoFile)) {
    $graph = Join-Path $mediaDir "video-$Variant.filter"
    $tone = Tone $v.Live
    [System.IO.File]::WriteAllText($graph, "$($v.Pattern)=size=2560x1440:rate=60:duration=10,drawbox=x=0:y=0:w=iw:h=ih:color=white:t=fill:enable='lt(mod(t,1),1/60)'[v];aevalsrc='$tone|$tone':s=48000:d=10[a]", $utf8)
    Invoke-Ffmpeg @('-nostdin', '-hide_banner', '-loglevel', 'error', '-y', '-filter_complex_script', "`"$graph`"",
        '-map', '[v]', '-map', '[a]', '-c:v', 'libx264', '-preset', 'veryfast', '-crf', '16', '-pix_fmt', 'yuv420p',
        '-c:a', 'flac', "`"$videoFile`"") 'video'

}
if (-not $black -and -not (Test-Path $vodFile)) {
    $graph = Join-Path $mediaDir "audio-$Variant.filter"
    $tone = Tone $v.Vod
    [System.IO.File]::WriteAllText($graph, "aevalsrc='$tone|$tone':s=48000:d=10[a]", $utf8)
    Invoke-Ffmpeg @('-nostdin', '-hide_banner', '-loglevel', 'error', '-y', '-filter_complex_script', "`"$graph`"",
        '-map', '[a]', '-c:a', 'flac', "`"$vodFile`"") 'audio'

}

# --- 2. Portable OBS configuration (only inside .local/obs/portable) ---------
$cfg = Join-Path $obsRoot 'config/obs-studio'
$prof = Join-Path $cfg 'basic/profiles/LSRTest'
$scenes = Join-Path $cfg 'basic/scenes'
New-Item -ItemType Directory -Force -Path $prof, $scenes | Out-Null
function Write-Text($path, $text) { [System.IO.File]::WriteAllText($path, $text, $utf8) }

$apiVer = (33 -shl 24) -bor (0 -shl 16) -bor 3
Write-Text (Join-Path $cfg 'global.ini') @"
[General]
LastVersion=$apiVer
EnableAutoUpdates=false
InfoIncrement=999999
"@
Write-Text (Join-Path $cfg 'user.ini') @"
[General]
FirstRun=true
ConfirmOnExit=false
EnableCustomServerVodTrack=true

[Basic]
Profile=LSRTest
ProfileDir=LSRTest
SceneCollection=LSRTest
SceneCollectionFile=LSRTest

[BasicWindow]
WarnBeforeStartingStream=false
WarnBeforeStoppingStream=false
"@
$overrideJson = (Get-Content -Raw $Override | ConvertFrom-Json | ConvertTo-Json -Depth 20 -Compress)
# OBS stores the override as {"text": "<config JSON as a string>"}.
$overrideValue = (@{ text = $overrideJson } | ConvertTo-Json -Compress)
$recDir = ($capDir -replace '\\', '/')
Write-Text (Join-Path $prof 'basic.ini') @"
[General]
Name=LSRTest

[Video]
BaseCX=2560
BaseCY=1440
OutputCX=2560
OutputCY=1440
FPSType=0
FPSCommon=60
ScaleType=bicubic
ColorFormat=NV12
ColorSpace=709
ColorRange=Full

[Audio]
SampleRate=48000
ChannelSetup=Stereo

[Output]
Mode=Advanced
Reconnect=true
RetryDelay=2
MaxRetries=3

[AdvOut]
TrackIndex=1
VodTrackIndex=2
VodTrackEnabled=true
Encoder=obs_nvenc_hevc_tex
AudioEncoder=ffmpeg_aac
ApplyServiceSettings=true
Track1Bitrate=192
Track2Bitrate=192
RecFilePath=$recDir

[Stream1]
EnableMultitrackVideo=true
MultitrackVideoConfigOverrideEnabled=$(if ($relayMode) { 'false' } else { 'true' })
MultitrackVideoConfigOverride=$overrideValue
MultitrackVideoMaximumAggregateBitrateAuto=true
MultitrackVideoMaximumVideoTracksAuto=true
"@
if ($relayMode) {
    $relayKey = (Get-Content -Raw $RelayKeyFile).Trim()
    $svc = @{ type = 'rtmp_common'; settings = @{ service = 'Twitch'; server = 'auto'; key = $relayKey; bwtest = $false } }
    Write-Text (Join-Path $prof 'service.json') ($svc | ConvertTo-Json -Compress)
} else {
    Write-Text (Join-Path $prof 'service.json') '{"type":"rtmp_custom","settings":{"server":"rtmp://127.0.0.1:19352/app","key":"local-capture","use_auth":false,"bwtest":false}}'
}

$uScene = [guid]::NewGuid().ToString()
$uVideo = [guid]::NewGuid().ToString()
$uVod = [guid]::NewGuid().ToString()
$vf = ($videoFile -replace '\\', '/')
$af = ($vodFile -replace '\\', '/')
Write-Text (Join-Path $scenes 'LSRTest.json') @"
{
  "name": "LSRTest",
  "current_scene": "Test",
  "current_program_scene": "Test",
  "scene_order": [ { "name": "Test" } ],
  "groups": [],
  "transitions": [],
  "transition_duration": 300,
  "sources": [
    { "id": "scene", "versioned_id": "scene", "name": "Test", "uuid": "$uScene", "mixers": 0,
      "settings": { "id_counter": 2, "custom_size": false, "items": [
        { "name": "Pattern", "source_uuid": "$uVideo", "visible": true, "locked": false, "id": 1,
          "pos": { "x": 0.0, "y": 0.0 }, "scale": { "x": 1.0, "y": 1.0 }, "align": 5, "bounds_type": 0, "rot": 0.0 },
        { "name": "VodTone", "source_uuid": "$uVod", "visible": true, "locked": false, "id": 2,
          "pos": { "x": 0.0, "y": 0.0 }, "scale": { "x": 1.0, "y": 1.0 }, "align": 5, "bounds_type": 0, "rot": 0.0 } ] } },
    { "id": "ffmpeg_source", "versioned_id": "ffmpeg_source", "name": "Pattern", "uuid": "$uVideo",
      "mixers": 1, "volume": 1.0, "muted": false, "monitoring_type": 0,
      "settings": { "is_local_file": true, "local_file": "$vf", "looping": true, "restart_on_activate": true, "hw_decode": false } },
    { "id": "ffmpeg_source", "versioned_id": "ffmpeg_source", "name": "VodTone", "uuid": "$uVod",
      "mixers": 2, "volume": 1.0, "muted": false, "monitoring_type": 0,
      "settings": { "is_local_file": true, "local_file": "$af", "looping": true, "restart_on_activate": true } }
  ]
}
"@
if ($black) {
    Write-Text (Join-Path $scenes 'LSRTest.json') @"
{
  "name": "LSRTest",
  "current_scene": "Test",
  "current_program_scene": "Test",
  "scene_order": [ { "name": "Test" } ],
  "groups": [],
  "transitions": [],
  "transition_duration": 300,
  "sources": [
    { "id": "scene", "versioned_id": "scene", "name": "Test", "uuid": "$uScene", "mixers": 0,
      "settings": { "id_counter": 0, "custom_size": false, "items": [] } }
  ]
}
"@
}

# --- Guard: the installed OBS configuration must not change ----------------
# Fingerprint every file (relative name, size, mtime) before and after. Only
# names are ever printed; contents are never read.
$installedCfg = Join-Path ([Environment]::GetFolderPath('ApplicationData')) 'obs-studio'
function Get-CfgFingerprint {
    $map = @{}
    if (Test-Path $installedCfg) {
        Get-ChildItem $installedCfg -Recurse -File -Force -ErrorAction SilentlyContinue | ForEach-Object {
            $map[$_.FullName.Substring($installedCfg.Length)] = "$($_.Length)/$($_.LastWriteTimeUtc.Ticks)"
        }
    }
    return $map
}
$before = Get-CfgFingerprint

# --- 3. Recorder ------------------------------------------------------------
$rec = Join-Path $root '.local/bin/lsr-dev.exe'
if (-not (Test-Path $rec)) { throw 'build lsr-dev first: scripts/go.ps1 build -o .local/bin/ ./cmd/...' }
$out = Join-Path $capDir "$Name.flv"
$recProc = $null
if (-not $relayMode) {
    $recProc = Start-Process -FilePath $rec -ArgumentList @('record', '-listen', '127.0.0.1:19352', '-out', $out, '-seconds', $Seconds) `
        -PassThru -NoNewWindow -RedirectStandardOutput (Join-Path $capDir "$Name.recorder.log")
    Start-Sleep -Milliseconds 500
}

# --- 4. OBS (portable, separate instance) -----------------------------------
$obsArgs = @('--portable', '--multi', '--disable-updater', '--disable-missing-files-check',
    '--profile', 'LSRTest', '--collection', 'LSRTest', '--startstreaming')
if ($relayMode) { $obsArgs += @('--config-url', $RelayConfigUrl) }
$obs = Start-Process -FilePath $obsExe -WorkingDirectory (Split-Path $obsExe) -PassThru -ArgumentList $obsArgs
if ($relayMode) {
    Write-Host "portable OBS started in relay mode; streaming for $Seconds s..."
    Start-Sleep -Seconds $Seconds
} else {
    Write-Host "portable OBS started; recording $Seconds s of stream..."
    $deadline = (Get-Date).AddSeconds($Seconds + 60)
    while (-not $recProc.HasExited -and (Get-Date) -lt $deadline) { Start-Sleep -Milliseconds 500 }
    if (-not $recProc.HasExited) { Stop-Process -Id $recProc.Id; Write-Warning 'recorder timed out' }
}

# Graceful close (WM_CLOSE) so OBS records a clean shutdown.
$null = $obs.CloseMainWindow()
if (-not $obs.WaitForExit(20000)) { Write-Warning 'OBS did not exit within 20 s; leaving it running for inspection' }
else { Write-Host 'portable OBS closed cleanly' }
if (-not $relayMode) { Get-Content (Join-Path $capDir "$Name.recorder.log") }

$after = Get-CfgFingerprint
$changed = @($before.Keys + $after.Keys | Sort-Object -Unique | Where-Object { $before[$_] -ne $after[$_] })
if ($changed.Count -gt 0) {
    Write-Warning "INSTALLED OBS CONFIGURATION CHANGED during this run ($($changed.Count) file(s)):"
    $changed | ForEach-Object { Write-Warning "  %APPDATA%\obs-studio$_" }
} else {
    Write-Host 'installed OBS configuration unchanged (verified)'
}
Write-Host "capture: .local/captures/$Name.flv"

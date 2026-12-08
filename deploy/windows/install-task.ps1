#Requires -Version 5.1
<#
.SYNOPSIS
    Richtet adlos-drop als Hintergrund-Aufgabe beim Windows-Login ein (ohne Admin-Rechte).
.EXAMPLE
    .\install-task.ps1 -BinaryPath "C:\Tools\adlos-drop.exe"
#>
param(
    [Parameter(Mandatory = $false)]
    [string]$BinaryPath = "$env:LOCALAPPDATA\Programs\adlos-drop\adlos-drop.exe",

    [Parameter(Mandatory = $false)]
    [string]$ConfigPath = "$env:APPDATA\adlos-drop\config.yaml",

    [Parameter(Mandatory = $false)]
    [string]$TaskName = "AdlosDrop"
)

$ErrorActionPreference = "Stop"

if (-not (Test-Path $BinaryPath)) {
    throw "adlos-drop.exe nicht gefunden unter: $BinaryPath"
}

$action = New-ScheduledTaskAction -Execute $BinaryPath -Argument "run --config `"$ConfigPath`""
$trigger = New-ScheduledTaskTrigger -AtLogOn
$settings = New-ScheduledTaskSettingsSet `
    -AllowStartIfOnBatteries `
    -DontStopIfGoingOnBatteries `
    -RestartCount 3 `
    -RestartInterval (New-TimeSpan -Minutes 1) `
    -ExecutionTimeLimit ([TimeSpan]::Zero)

Register-ScheduledTask `
    -TaskName $TaskName `
    -Action $action `
    -Trigger $trigger `
    -Settings $settings `
    -Description "Ende-zu-Ende-verschluesselter Empfangs-Daemon fuer den Adlos Messenger" `
    -Force | Out-Null

Start-ScheduledTask -TaskName $TaskName
Write-Host "Adlos Drop wurde als Windows-Autostart-Task '$TaskName' eingerichtet und gestartet."

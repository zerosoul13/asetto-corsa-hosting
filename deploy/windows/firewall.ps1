<#
.SYNOPSIS
  Lets friends on your Tailscale network reach your Assetto Corsa server through Windows Firewall.

.DESCRIPTION
  Creates inbound Allow rules for AssettoServer.exe, from the Tailscale range
  100.64.0.0/10 only, for the three ports in <ServerDir>\cfg\server_cfg.ini:
  TCP_PORT (game), UDP_PORT (game) and HTTP_PORT (Content Manager).
  It never opens an RCON port. The rules live in one group, so running the
  script again replaces them, and -Remove deletes them. Run it as administrator.

  With -Rcon <port> it instead creates one inbound Block rule for that TCP
  port, for every address and every network profile, in its own group. Block
  beats Allow, including Tailscale's own "Tailscale-In" rule, so nothing but
  this PC can reach the port. hostd turns live controls on only when it finds
  that rule. The port may not be one of the game ports.

.PARAMETER ServerDir
  Folder that holds cfg\server_cfg.ini. Default: the current folder.

.PARAMETER AssettoExe
  Path to AssettoServer.exe. Default: AssettoServer.exe inside ServerDir.

.PARAMETER Rcon
  The TCP port AssettoServer's RCON will use (hostd's -rcon-port; default
  HTTP_PORT + 1). Creates the Block rule for it and stops: no Allow rule is
  created or changed.

.PARAMETER Remove
  Delete the rules this script created (the Allow rules and the RCON Block
  rule) and stop.
#>
[CmdletBinding()]
param(
    [string]$ServerDir = (Get-Location).Path,
    [string]$AssettoExe,
    [int]$Rcon,
    [switch]$Remove
)
$ErrorActionPreference = 'Stop'

$identity = [Security.Principal.WindowsIdentity]::GetCurrent()
if (-not (New-Object Security.Principal.WindowsPrincipal $identity).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
    throw 'Run this script as administrator: right-click PowerShell, choose "Run as administrator", then run it again.'
}

$group = 'Asetto Corsa Hosting (tailnet)'
$rconGroup = 'Asetto Corsa Hosting (RCON block)'
if ($Remove) {
    Get-NetFirewallRule -Group $group -ErrorAction SilentlyContinue | Remove-NetFirewallRule
    Get-NetFirewallRule -Group $rconGroup -ErrorAction SilentlyContinue | Remove-NetFirewallRule
    Write-Host "Removed the rules in groups '$group' and '$rconGroup'."
    return
}

$cfg = Join-Path $ServerDir 'cfg\server_cfg.ini'
if (-not (Test-Path -LiteralPath $cfg -PathType Leaf)) {
    throw "server_cfg.ini not found at $cfg. Pass -ServerDir."
}

# Same defaults as AssettoServer; only the [SERVER] section counts.
$ports = @{ TCP_PORT = 9600; UDP_PORT = 9600; HTTP_PORT = 8081 }
$inServer = $false
foreach ($line in Get-Content -LiteralPath $cfg) {
    $line = $line.Trim()
    if ($line -match '^\[(.+)\]$') { $inServer = $Matches[1].Trim() -eq 'SERVER'; continue }
    if (-not $inServer -or $line -match '^[;#]') { continue }
    if ($line -match '^(TCP_PORT|UDP_PORT|HTTP_PORT)\s*=\s*(.*)$') {
        $value = $Matches[2].Trim()
        $number = 0
        if (-not [int]::TryParse($value, [ref]$number) -or $number -lt 1 -or $number -gt 65535) {
            throw "$($Matches[1]) in $cfg is '$value': it must be a number from 1 to 65535."
        }
        $ports[$Matches[1]] = $number
    }
}

if ($PSBoundParameters.ContainsKey('Rcon')) {
    if ($Rcon -lt 1 -or $Rcon -gt 65535) { throw "-Rcon is ${Rcon}: it must be a number from 1 to 65535." }
    if ($ports.Values -contains $Rcon) {
        throw "-Rcon $Rcon is one of the game ports in $cfg. RCON needs a port of its own."
    }
    Get-NetFirewallRule -Group $rconGroup -ErrorAction SilentlyContinue | Remove-NetFirewallRule
    New-NetFirewallRule -Group $rconGroup -Direction Inbound -Action Block -Protocol TCP -LocalPort $Rcon `
        -RemoteAddress Any -Profile Any -DisplayName "AssettoServer RCON TCP $Rcon (blocked)" | Out-Null
    Write-Host "Blocked inbound TCP $Rcon on every network profile. Only this PC can reach RCON."
    Write-Host "Remove it with: .\firewall.ps1 -Remove"
    return
}

if (-not $AssettoExe) { $AssettoExe = Join-Path $ServerDir 'AssettoServer.exe' }
if (-not (Test-Path -LiteralPath $AssettoExe -PathType Leaf)) {
    throw "AssettoServer.exe not found at $AssettoExe. Pass -AssettoExe or -ServerDir."
}
$AssettoExe = (Resolve-Path -LiteralPath $AssettoExe).Path

# Everything is valid: only now replace the old rules, so a mistake above
# never leaves the server without them.
Get-NetFirewallRule -Group $group -ErrorAction SilentlyContinue | Remove-NetFirewallRule

$common = @{
    Group         = $group
    Direction     = 'Inbound'
    Action        = 'Allow'
    Program       = $AssettoExe
    RemoteAddress = '100.64.0.0/10'
    Profile       = 'Any'
}
$rules = @(
    @{ Protocol = 'TCP'; Port = $ports.TCP_PORT;  Label = 'game' },
    @{ Protocol = 'UDP'; Port = $ports.UDP_PORT;  Label = 'game' },
    @{ Protocol = 'TCP'; Port = $ports.HTTP_PORT; Label = 'HTTP' }
)
foreach ($r in $rules) {
    New-NetFirewallRule @common -DisplayName "AssettoServer $($r.Label) $($r.Protocol) $($r.Port) (tailnet)" `
        -Protocol $r.Protocol -LocalPort $r.Port | Out-Null
    Write-Host "Allowed $($r.Protocol) $($r.Port) from the tailnet."
}
Write-Host "Done. Remove these rules with: .\firewall.ps1 -Remove"

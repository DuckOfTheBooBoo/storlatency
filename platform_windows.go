package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

const ioEngine = "windowsaio"

func powershell(ctx context.Context, script string) *exec.Cmd {
	return exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script)
}

func listDrives(ctx context.Context) ([]drive, error) {
	script := `$ErrorActionPreference = 'Stop'
 [Console]::OutputEncoding = [Text.UTF8Encoding]::new($false)
 $media = @(Get-PhysicalDisk)
 $disks = @(Get-Disk | ForEach-Object {
   $disk = $_
   $match = @($media | Where-Object { $_.SerialNumber -and $disk.SerialNumber -and $_.SerialNumber.Trim() -eq $disk.SerialNumber.Trim() })
   $kind = if ($match.Count -eq 1) { [string]$match[0].MediaType } else { '' }
   [pscustomobject]@{Number=$disk.Number; FriendlyName=$disk.FriendlyName; SerialNumber=$disk.SerialNumber; Size=$disk.Size; Bus=[string]$disk.BusType; Media=$kind; Offline=$disk.IsOffline; System=$disk.IsSystem; Boot=$disk.IsBoot}
 })
 ConvertTo-Json -InputObject $disks -Compress`
	raw, err := powershell(ctx, script).Output()
	if err != nil {
		return nil, fmt.Errorf("Get-Disk: %w", err)
	}
	var disks []struct {
		Number                                 int
		FriendlyName, SerialNumber, Bus, Media string
		Size                                   uint64
		Offline, System, Boot                  bool
	}
	if err = json.Unmarshal(raw, &disks); err != nil {
		return nil, err
	}
	out := make([]drive, 0)
	for _, b := range disks {
		d := drive{ID: `\\.\PhysicalDrive` + strconv.Itoa(b.Number), Model: b.FriendlyName, Serial: strings.TrimSpace(b.SerialNumber), Size: b.Size}
		switch {
		case b.Bus == "NVMe":
			d.Profile = "nvme"
		case (b.Bus == "SATA" || b.Bus == "ATA") && b.Media == "HDD":
			d.Profile = "hdd"
		case (b.Bus == "SATA" || b.Bus == "ATA") && b.Media == "SSD":
			d.Profile = "sata-ssd"
		case b.Bus == "SATA" || b.Bus == "ATA":
			d.Profile = "sata"
			d.Blocked = "Windows could not identify the SATA media type."
		default:
			continue
		}
		if !b.Offline || b.System || b.Boot {
			d.Blocked = "Only offline, non-system disks can be tested."
		}
		if d.Blocked == "" {
			f, err := os.Open(d.ID)
			if err != nil {
				d.Blocked = "Raw disk access is unavailable. Check administrator permissions."
			} else {
				f.Close()
			}
		}
		out = append(out, d)
	}
	return out, nil
}

func checkDrive(d drive) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	ds, err := listDrives(ctx)
	if err != nil {
		return err
	}
	for _, now := range ds {
		if now.ID == d.ID && now.Size == d.Size && now.Serial == d.Serial && now.Model == d.Model && now.Profile == d.Profile {
			if now.Blocked != "" {
				return fmt.Errorf("%s", now.Blocked)
			}
			return nil
		}
	}
	return fmt.Errorf("the selected disk changed or is no longer available")
}

func diagnostics(d drive, side string) []diagnostic {
	pd := "/dev/pd" + strings.TrimPrefix(d.ID, `\\.\PhysicalDrive`)
	return []diagnostic{
		{"smart-" + side + ".json", []string{"smartctl", "-x", "-j", pd}},
		{"system-" + side + ".txt", []string{"wevtutil.exe", "qe", "System", "/q:*[System[Provider[@Name='disk' or @Name='stornvme' or @Name='storahci' or @Name='storport' or @Name='Microsoft-Windows-WHEA-Logger']]]", "/c:100", "/rd:true", "/f:text"}},
	}
}

func monitor(context.Context, drive, string) {}

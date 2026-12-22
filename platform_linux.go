package main

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const ioEngine = "libaio"

var nativeDisk = regexp.MustCompile(`^/dev/(nvme[0-9]+n[0-9]+|sd[a-z]+)$`)

type block struct {
	Name, Path, Model, Serial, Tran, Type string
	Size                                  uint64
	Rota                                  bool
	Mountpoints                           []string
	Children                              []block
}

func listDrives(ctx context.Context) ([]drive, error) {
	raw, err := exec.CommandContext(ctx, "lsblk", "--json", "--bytes", "--tree", "-o", "NAME,PATH,MODEL,SERIAL,TRAN,TYPE,SIZE,ROTA,MOUNTPOINTS").Output()
	if err != nil {
		return nil, fmt.Errorf("lsblk: %w", err)
	}
	var tree struct{ Blockdevices []block }
	if err = json.Unmarshal(raw, &tree); err != nil {
		return nil, err
	}
	swaps, swapErr := os.ReadFile("/proc/swaps")
	result := make([]drive, 0)
	for _, b := range tree.Blockdevices {
		if b.Type != "disk" || !nativeDisk.MatchString(b.Path) {
			continue
		}
		d := drive{ID: b.Path, Model: strings.TrimSpace(b.Model), Serial: strings.TrimSpace(b.Serial), Size: b.Size}
		switch {
		case b.Tran == "nvme" && strings.HasPrefix(b.Path, "/dev/nvme"):
			d.Profile = "nvme"
		case b.Tran == "sata" || b.Tran == "ata":
			d.Profile = "sata-ssd"
			if b.Rota {
				d.Profile = "hdd"
			}
		default:
			continue
		}
		if swapErr != nil {
			d.Blocked = "Cannot verify active swap devices."
		} else {
			activeSwaps := make(map[string]bool)
			for _, line := range strings.Split(string(swaps), "\n")[1:] {
				fields := strings.Fields(line)
				if len(fields) == 0 {
					continue
				}
				path, err := filepath.EvalSymlinks(fields[0])
				if err != nil {
					path = fields[0]
				}
				activeSwaps[path] = true
			}
			d.Blocked = busyBlock(b, activeSwaps)
		}
		info, err := os.Stat(b.Path)
		if d.Blocked == "" && (err != nil || info.Mode()&os.ModeDevice == 0 || info.Mode()&os.ModeCharDevice != 0) {
			d.Blocked = "Raw block device is unavailable."
		}
		if d.Blocked == "" {
			f, err := os.Open(b.Path)
			if err != nil {
				d.Blocked = "Raw disk access requires elevated permissions."
			} else {
				f.Close()
			}
		}
		result = append(result, d)
	}
	return result, nil
}

func busyBlock(b block, swaps map[string]bool) string {
	if b.Type != "disk" && b.Type != "part" {
		return "The disk has an active mapped device."
	}
	for _, mount := range b.Mountpoints {
		if mount != "" {
			return "The disk or a partition is mounted."
		}
	}
	if swaps[b.Path] {
		return "The disk is used for swap."
	}
	holders, err := os.ReadDir(filepath.Join("/sys/class/block", b.Name, "holders"))
	if err != nil {
		return "Cannot verify the disk is idle."
	}
	if len(holders) > 0 {
		return "The disk has an active holder."
	}
	for _, child := range b.Children {
		if reason := busyBlock(child, swaps); reason != "" {
			return reason
		}
	}
	return ""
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
	checks := []diagnostic{
		{"smart-" + side + ".json", []string{"smartctl", "-x", "-j", d.ID}},
		{"kernel-" + side + ".txt", []string{"dmesg", "--time-format", "iso"}},
	}
	if side == "before" {
		checks = append(checks, diagnostic{"pcie.txt", []string{"lspci", "-nnvv"}},
			diagnostic{"environment.txt", []string{"lsblk", "-o", "NAME,SIZE,MODEL,SERIAL,TRAN,MOUNTPOINTS"}})
	}
	if d.Profile == "nvme" {
		controller := d.ID[:strings.LastIndex(d.ID, "n")]
		checks = append(checks, diagnostic{"nvme-smart-" + side + ".json", []string{"nvme", "smart-log", controller, "-o", "json"}},
			diagnostic{"nvme-errors-" + side + ".txt", []string{"nvme", "error-log", controller}})
		if side == "before" {
			checks = append(checks, diagnostic{"nvme-controller.txt", []string{"nvme", "id-ctrl", controller, "-H"}},
				diagnostic{"nvme-namespace.txt", []string{"nvme", "id-ns", d.ID, "-H"}})
		}
	}
	return checks
}

func monitor(ctx context.Context, d drive, dir string) {
	kernelDone, ioDone := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(kernelDone)
		_ = capture(ctx, dir, diagnostic{"kernel-live.txt", []string{"dmesg", "--follow-new", "--time-format", "iso"}})
	}()
	go func() {
		defer close(ioDone)
		_ = capture(ctx, dir, diagnostic{"iostat.txt", []string{"iostat", "-xz", "-t", "-y", "1"}})
	}()
	collectBlockSamples(ctx, d, dir)
	<-kernelDone
	<-ioDone
}

func blockCounters(path string) ([11]uint64, error) {
	var counters [11]uint64
	data, err := os.ReadFile(path)
	if err != nil {
		return counters, err
	}
	fields := strings.Fields(string(data))
	if len(fields) < len(counters) {
		return counters, fmt.Errorf("incomplete block statistics")
	}
	for i := range counters {
		counters[i], err = strconv.ParseUint(fields[i], 10, 64)
		if err != nil {
			return counters, err
		}
	}
	return counters, nil
}

func collectBlockSamples(ctx context.Context, d drive, dir string) {
	path := filepath.Join("/sys/class/block", filepath.Base(d.ID), "stat")
	previous, err := blockCounters(path)
	if err != nil {
		return
	}
	file, err := os.OpenFile(filepath.Join(dir, "device-samples.csv"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return
	}
	defer file.Close()
	writer := csv.NewWriter(file)
	_ = writer.Write([]string{"elapsed_s", "interval_s", "read_MB_s", "write_MB_s", "busy_pct", "read_await_ms", "inflight", "completed_ios"})
	writer.Flush()
	start := time.Now()
	last := start
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		current, err := blockCounters(path)
		if err != nil {
			return
		}
		now := time.Now()
		seconds := now.Sub(last).Seconds()
		var change [11]uint64
		valid := true
		for i := range current {
			if i == 8 {
				continue
			} // In-flight I/O is a gauge.
			if current[i] < previous[i] {
				valid = false
				break
			}
			change[i] = current[i] - previous[i]
		}
		previous, last = current, now
		if !valid || seconds <= 0 {
			continue
		}
		await := ""
		if change[0] > 0 {
			await = fmt.Sprintf("%.3f", float64(change[3])/float64(change[0]))
		}
		_ = writer.Write([]string{
			fmt.Sprintf("%.3f", now.Sub(start).Seconds()),
			fmt.Sprintf("%.3f", seconds),
			fmt.Sprintf("%.4f", float64(change[2])*512/seconds/1e6),
			fmt.Sprintf("%.4f", float64(change[6])*512/seconds/1e6),
			fmt.Sprintf("%.3f", min(100, float64(change[9])/seconds/10)),
			await,
			strconv.FormatUint(current[8], 10),
			strconv.FormatUint(change[0]+change[4], 10),
		})
		writer.Flush()
		if writer.Error() != nil {
			return
		}
	}
}

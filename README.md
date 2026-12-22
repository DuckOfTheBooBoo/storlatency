# Storlatency

A local, read-only storage benchmark with a browser interface. Select a native NVMe or SATA disk, run one workload or all four, and compare throughput, IOPS, and completion latency. Results and diagnostic files are stored locally.

## Build

Go 1.23 or newer is required. The executable embeds the HTML, CSS, JavaScript, and Inter font. The browser does not need Internet access.

```sh
# Linux
CGO_ENABLED=0 go build -trimpath -o storlatency .

# Windows 11 x64, cross-compiled from Linux
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -o storlatency.exe .
```

On Windows, build natively with `go build -trimpath -o storlatency.exe .`.

## Run

Install the Flexible I/O Tester (`fio`) separately and ensure that `fio --version` starts with `fio-`. Optional diagnostics use the tools listed below. Launch the executable in a terminal and open <http://127.0.0.1:3000>.

- **Linux** uses `lsblk` from util-linux for discovery. Run the executable with permissions to read the selected disk. Use a live system or a separate boot disk. Mounted disks, active swap, and disks with active holders are blocked. Optional collectors use smartmontools, nvme-cli, sysstat, pciutils, and kernel logs. On Fedora, Ubuntu/Debian, or Arch, install `fio smartmontools nvme-cli sysstat pciutils` with the distribution's package manager.
- **Windows 11** uses the Storage PowerShell module for discovery. Run the executable from an Administrator terminal. Only offline disks that are neither boot nor system disks are eligible. Choose a spare disk and use Disk Management to take it offline. Install Windows builds of fio and optionally smartmontools. Windows collects SMART and storage-related System event logs. Linux-specific kernel, sysstat, and PCIe tools are used only on Linux.

The server listens on loopback by default. Keep it on a trusted machine and avoid exposing the benchmark controls or diagnostic files to other users. Results can contain disk serial numbers and host details. Use `-data <directory>` to choose a results folder or `-listen <address>` to change the bind address. The default results folder is `storlatency/runs` under the running user's configuration directory.

## Workloads

| Workload | Block size | Queue depth | Duration |
| --- | --- | --- | --- |
| Sequential read | 1 MiB | 8 | 60 s |
| Random read | 4 KiB | 1 | 120 s |
| Queued random read | 4 KiB | 32 (SSD) or 8 (HDD) | 120 s |
| Asset streaming | 4–1,024 KiB mixed | 8 | 300 s |

The server starts each workload on a background goroutine. The browser receives one-second throughput updates over server-sent events. The final table uses fio's decimal MB/s, IOPS, and mean, 99.9th-percentile, and maximum completion latency. The suite takes about ten minutes plus diagnostics and pauses. It reports measurements, command failures, and diagnostic files without a preliminary health classification.

USB, SAS, RAID, and virtual disks are outside the benchmark's supported scope.

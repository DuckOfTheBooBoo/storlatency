package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

func (s *server) execute(id string, d drive, steps []step) {
	dir := filepath.Join(s.dir, id)
	status := "Finished"
	if err := checkDrive(d); err != nil {
		s.note(err.Error())
		status = "Incomplete"
	} else if version, err := exec.Command("fio", "--version").Output(); err != nil || !strings.HasPrefix(string(version), "fio-") {
		s.note("Install the Flexible I/O Tester (fio) and put it on PATH.")
		status = "Incomplete"
	} else {
		ctx, stop := context.WithCancel(context.Background())
		s.collect(dir, diagnostics(d, "before"))
		done := make(chan struct{})
		go func() { defer close(done); monitor(ctx, d, dir) }()
		for i, step := range steps {
			s.update(func(r *run) { r.Steps[i].State = "Running" })
			result, err := s.benchmark(dir, d, step.Workload)
			s.update(func(r *run) {
				r.Steps[i].Result = result
				r.Steps[i].State = "Finished"
				if err != nil {
					r.Steps[i].State = "Error"
					r.Steps[i].Error = err.Error()
				}
			})
			if err != nil {
				status = "Incomplete"
				break
			}
			if i+1 < len(steps) {
				time.Sleep(3 * time.Second)
			}
		}
		stop()
		<-done
		s.collect(dir, diagnostics(d, "after"))
	}
	s.update(func(r *run) {
		for i := range r.Steps {
			if r.Steps[i].State == "Queued" {
				r.Steps[i].State = "Skipped"
			}
		}
		files, err := os.ReadDir(dir)
		if err != nil {
			r.Notes = append(r.Notes, err.Error())
			status = "Incomplete"
		}
		for _, f := range files {
			if !f.IsDir() {
				r.Files = append(r.Files, f.Name())
			}
		}
		r.Files = append(r.Files, "result.json")
		r.State = status
		data, err := json.MarshalIndent(r, "", "  ")
		if err == nil {
			err = os.WriteFile(filepath.Join(dir, "result.tmp"), data, 0600)
		}
		if err == nil {
			err = os.Rename(filepath.Join(dir, "result.tmp"), filepath.Join(dir, "result.json"))
		}
		if err != nil {
			r.Notes = append(r.Notes, "Could not save results: "+err.Error())
			r.State = "Save failed"
			r.Files = r.Files[:len(r.Files)-1]
		}
	})
	s.mu.Lock()
	if s.active.State == "Save failed" {
		s.unsaved = s.active
	}
	s.active = nil
	s.mu.Unlock()
}

func (s *server) note(message string) {
	s.update(func(r *run) { r.Notes = append(r.Notes, message) })
}

type diagnostic struct {
	name string
	args []string
}

func (s *server) collect(dir string, checks []diagnostic) {
	for _, c := range checks {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		err := capture(ctx, dir, c)
		cancel()
		if err != nil {
			if c.args[0] == "smartctl" {
				if e, ok := err.(*exec.ExitError); ok && e.ExitCode() > 0 && e.ExitCode()&7 == 0 {
					continue
				}
			}
			s.note(c.name + ": " + err.Error())
		}
	}
}

func capture(ctx context.Context, dir string, c diagnostic) error {
	cmd := exec.CommandContext(ctx, c.args[0], c.args[1:]...)
	if cmd.Err != nil {
		return cmd.Err
	}
	f, err := os.OpenFile(filepath.Join(dir, c.name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	cmd.Stdout = f
	cmd.Stderr = f
	return cmd.Run()
}

type fioReport struct {
	Jobs []struct {
		Error int
		Read  struct {
			Bytes     uint64  `json:"io_bytes"`
			Bandwidth float64 `json:"bw_bytes"`
			Runtime   int
			IOPS      float64
			Latency   struct {
				Mean, Max  float64
				Percentile map[string]float64
			} `json:"clat_ns"`
		}
		Write, Trim struct {
			Bytes uint64 `json:"io_bytes"`
		}
	}
}

func (s *server) benchmark(dir string, d drive, test workload) (*measurement, error) {
	if err := checkDrive(d); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(test.Seconds+90)*time.Second)
	defer cancel()
	args := []string{
		"--readonly", "--name=" + test.ID, "--filename=" + d.ID, "--allow_file_create=0", "--create_on_open=0",
		"--direct=1", "--ioengine=" + ioEngine, "--numjobs=1", "--thread", "--time_based",
		"--runtime=" + strconv.Itoa(test.Seconds), "--group_reporting", "--randrepeat=1",
		"--randseed=20261208", "--clat_percentiles=1", "--percentile_list=50:95:99:99.9:99.99:100",
		"--output-format=json", "--status-interval=1", "--rw=" + test.Pattern,
		"--iodepth=" + strconv.Itoa(test.Depth), test.Block,
	}
	cmd := exec.CommandContext(ctx, "fio", args...)
	raw, err := os.OpenFile(filepath.Join(dir, test.ID+"-fio.json-stream"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return nil, err
	}
	defer raw.Close()
	stderr, err := os.OpenFile(filepath.Join(dir, test.ID+".stderr"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return nil, err
	}
	defer stderr.Close()
	output, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	cmd.Stderr = stderr
	if err = cmd.Start(); err != nil {
		return nil, err
	}
	final, decodeErr := readFIO(io.TeeReader(output, raw), test.ID, func(point sample) {
		s.update(func(r *run) { r.Samples = append(r.Samples, point) })
	})
	// Drain stdout even after invalid JSON so fio can exit normally.
	_, _ = io.Copy(raw, output)
	if waitErr := cmd.Wait(); waitErr != nil {
		return nil, fmt.Errorf("fio: %w (see stderr)", waitErr)
	}
	return fioMeasurement(final, decodeErr, test.Seconds)
}

func fioMeasurement(final fioReport, err error, seconds int) (*measurement, error) {
	if err != io.EOF || len(final.Jobs) != 1 {
		return nil, fmt.Errorf("invalid or missing fio measurements")
	}
	job := final.Jobs[0]
	read := job.Read
	if job.Error != 0 || job.Write.Bytes != 0 || job.Trim.Bytes != 0 || read.Bytes == 0 || read.Runtime < seconds*950 {
		return nil, fmt.Errorf("fio reported an error or incomplete read measurements")
	}
	for key, value := range read.Latency.Percentile {
		if p, err := strconv.ParseFloat(key, 64); err == nil && p == 99.9 {
			return &measurement{read.Bandwidth / 1e6, read.IOPS, read.Latency.Mean / 1e6, value / 1e6, read.Latency.Max / 1e6}, nil
		}
	}
	return nil, fmt.Errorf("fio did not report the 99.9th latency percentile")
}

func readFIO(reader io.Reader, id string, emit func(sample)) (fioReport, error) {
	dec := json.NewDecoder(reader)
	var final fioReport
	var lastBytes uint64
	var lastMS int
	for {
		var report fioReport
		err := dec.Decode(&report)
		if err != nil {
			return final, err
		}
		if len(report.Jobs) != 1 {
			continue
		}
		final = report
		read := report.Jobs[0].Read
		if read.Runtime > lastMS && read.Bytes >= lastBytes {
			point := sample{id, float64(read.Runtime) / 1000, float64(read.Bytes-lastBytes) / float64(read.Runtime-lastMS) / 1000}
			lastMS, lastBytes = read.Runtime, read.Bytes
			emit(point)
		}
	}
}

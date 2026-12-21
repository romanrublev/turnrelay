package finalmask_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"sync"
	"testing"
)

type result struct {
	Trial      int       `json:"trial"`
	Arm        string    `json:"arm"`
	RTT        []float64 `json:"rtt_ms,omitempty"`
	Mbps       float64   `json:"mbps,omitempty"`
	Recovery   string    `json:"recovery"`
	RecoveryMS float64   `json:"recovery_ms,omitempty"`
	Error      string    `json:"error,omitempty"`
}

// The PR caches TURN allocations at package scope. Isolate each sample
// in a fresh process, serializing the performance portion via a pipe.
// Slow post-restart waits may overlap, with a bound on live processes.
func TestMain(m *testing.M) {
	if os.Getenv("COMPARISON_ARM") != "" {
		os.Exit(m.Run())
	}
	n := 1
	if v := os.Getenv("TRIALS"); v != "" {
		var err error
		if n, err = strconv.Atoi(v); err != nil || n < 1 {
			fmt.Fprintln(os.Stderr, "TRIALS must be a positive integer")
			os.Exit(2)
		}
	}
	var wg sync.WaitGroup
	live := make(chan struct{}, 12)
	results := make(chan result)
	go func() {
		for i := 1; i <= n; i++ {
			for _, arm := range []string{"direct", "standard", "default", "explicit", "auto"} {
				live <- struct{}{}
				ready := make(chan struct{})
				wg.Go(func() {
					results <- launch(i, arm, ready)
					<-live
				})
				<-ready
			}
		}
		wg.Wait()
		close(results)
	}()
	status := 0
	enc := json.NewEncoder(os.Stdout)
	for row := range results {
		if row.Error != "" {
			status = 1
		}
		if err := enc.Encode(row); err != nil {
			panic(err)
		}
	}
	os.Exit(status)
}

func launch(trial int, arm string, ready chan struct{}) result {
	r, w, err := os.Pipe()
	if err != nil {
		panic(err)
	}
	defer r.Close()
	cmd := exec.Command(os.Args[0], "-test.run=^TestTrial$", "-test.timeout=25s")
	cmd.Env = append(os.Environ(), "COMPARISON_ARM="+arm)
	cmd.ExtraFiles = []*os.File{w}
	var logs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &logs, &logs
	err = cmd.Start()
	w.Close()
	var row result
	if err == nil {
		// The child writes whitespace before restart and JSON at cleanup.
		// Early failures release the next measurement on JSON or EOF.
		buf := bufio.NewReader(r)
		_, _ = buf.Peek(1)
		close(ready)
		err = json.NewDecoder(buf).Decode(&row)
		if exit := cmd.Wait(); exit != nil {
			err = fmt.Errorf("%w: %s", exit, logs.String())
		}
	} else {
		close(ready)
	}
	row.Trial, row.Arm = trial, arm
	if err != nil {
		row.Error = err.Error()
		row.Recovery = "error"
		row.RecoveryMS = 0
	}
	return row
}

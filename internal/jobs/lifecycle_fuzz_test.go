package jobs

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/kevintcoughlin/lazydeck/internal/client"
)

// Run it for longer with, for example:
//
//	go test ./internal/jobs -run '^$' -fuzz '^FuzzJobLifecycle$' -fuzztime 30s
//
// Plain `go test` runs only the seeds below.

// How a fuzzed job's run ends once it is released.
const (
	endOK = iota
	endError
	endCLIError
	endPanic
	endKinds
)

type fuzzJob struct {
	job       *Job
	device    string
	release   chan int // buffered: the outcome run returns with
	released  bool
	outcome   int
	cancelled bool
	// cancelledFirst: Cancel came before release, so run cannot have
	// returned an outcome of its own before the context was cancelled.
	cancelledFirst bool
}

// FuzzJobLifecycle drives a Manager with arbitrary submit, finish and
// cancel sequences across a few devices and a small concurrency limit, and
// checks the state machine after every step: a device takes a new job
// exactly when it has none in flight, no more than the limit run at once,
// nothing is left queued while a slot is free, every job ends in the state
// its history allows, its events are numbered and ordered, and the
// completion hook fires once per job with the device already free.
func FuzzJobLifecycle(f *testing.F) {
	f.Add(uint8(1), []byte{0, 1, 2, 0x40, 0x41, 0x80, 0x42})
	f.Add(uint8(2), []byte{0, 0, 1, 2, 3, 0x80, 0x81, 0x40, 0x4b, 0, 0x55})
	f.Add(uint8(0), []byte{3, 2, 1, 0, 0x83, 0x82, 0x81, 0x80, 0xc0, 0xff})
	f.Add(uint8(3), []byte{0, 0x4c, 1, 0x4d, 2, 0x8e, 0x46, 3, 0x47, 0})
	f.Fuzz(func(t *testing.T, limit uint8, ops []byte) {
		if len(ops) > 64 {
			ops = ops[:64]
		}
		max := int(limit%3) + 1
		m := NewManager(max)

		var mu sync.Mutex
		completions := map[string]int{}
		m.SetOnComplete(func(s Snapshot) {
			mu.Lock()
			defer mu.Unlock()
			completions[s.ID]++
			if !s.Status.terminal() {
				t.Errorf("completion hook got job %s in state %s", s.ID, s.Status)
			}
			m.mu.Lock()
			holder := m.deviceBusy[s.DeviceID]
			m.mu.Unlock()
			if holder == s.ID {
				t.Errorf("completion hook for %s ran with its device still busy", s.ID)
			}
		})

		var all []*fuzzJob
		active := func(device string) *fuzzJob {
			for _, j := range all {
				if j.device == device && !j.job.Snapshot().Status.terminal() {
					return j
				}
			}
			return nil
		}

		// settle waits until nothing more can happen without another op:
		// every running job is waiting for its release, and no job sits
		// queued while a slot is free. Not getting there is a stuck state.
		settle := func(after string) {
			t.Helper()
			deadline := time.Now().Add(5 * time.Second)
			for {
				running, queued, pending := 0, 0, 0
				for _, j := range all {
					switch j.job.Snapshot().Status {
					case Running:
						running++
						if j.released || j.cancelled {
							pending++
						}
					case Queued:
						queued++
						if j.cancelled {
							pending++
						}
					}
				}
				// The jobs are read one after another, so while one is
				// finishing its successor can already read as running:
				// the count means something only once none is owed a
				// finish, when a job can only go from queued to running.
				if pending == 0 && running > max {
					t.Fatalf("after %s: %d jobs running, limit %d", after, running, max)
				}
				if pending == 0 && (queued == 0 || running == max) {
					return
				}
				if time.Now().After(deadline) {
					t.Fatalf("after %s: stuck with %d running, %d queued, %d owed a finish (limit %d)", after, running, queued, pending, max)
				}
				time.Sleep(50 * time.Microsecond)
			}
		}

		for i, op := range ops {
			desc := fmt.Sprintf("op %d (%#x)", i, op)
			switch op >> 6 {
			case 0: // submit to one of four devices
				device := fmt.Sprintf("deck-%d", op&3)
				busy := active(device) != nil
				fj := &fuzzJob{device: device, release: make(chan int, 1)}
				job, err := m.SubmitAs("session", device, "deploy", func(ctx context.Context, report func(string)) error {
					report("working")
					select {
					case outcome := <-fj.release:
						switch outcome {
						case endError:
							return errors.New("rsync: connection unexpectedly closed")
						case endCLIError:
							return &client.CLIError{Kind: "unreachable", Message: "no route to host"}
						case endPanic:
							panic("boom")
						}
						return nil
					case <-ctx.Done():
						return ctx.Err()
					}
				})
				if busy != errors.Is(err, ErrDeviceBusy) {
					t.Fatalf("%s: submit to %s with a job in flight = %v, got %v", desc, device, busy, err)
				}
				if err == nil {
					fj.job = job
					all = append(all, fj)
				}
			case 1: // let a job's run return
				if len(all) == 0 {
					continue
				}
				fj := all[int(op&0x0f)%len(all)]
				if !fj.released {
					fj.released, fj.outcome = true, int(op>>4&3)%endKinds
					fj.release <- fj.outcome
				}
			case 2: // cancel a job
				if len(all) == 0 {
					continue
				}
				fj := all[int(op&0x3f)%len(all)]
				if !fj.job.Snapshot().Status.terminal() && !fj.released {
					fj.cancelledFirst = true
				}
				if _, err := m.Cancel(fj.job.ID); err != nil {
					t.Fatalf("%s: cancel: %v", desc, err)
				}
				fj.cancelled = true
			default:
				if _, err := m.Cancel(fmt.Sprintf("job_%016x", op)); !errors.Is(err, ErrNotFound) {
					t.Fatalf("%s: cancelling an unknown job = %v", desc, err)
				}
			}
			settle(desc)
		}

		for _, fj := range all {
			if !fj.released {
				fj.released, fj.outcome = true, endOK
				fj.release <- endOK
			}
		}
		settle("releasing everything")
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := m.Shutdown(ctx); err != nil {
			t.Fatalf("shutdown with every job finished: %v", err)
		}
		m.mu.Lock()
		busy := len(m.deviceBusy)
		m.mu.Unlock()
		if busy != 0 {
			t.Fatalf("%d devices still busy after every job finished", busy)
		}

		mu.Lock()
		defer mu.Unlock()
		for _, fj := range all {
			snap := fj.job.Snapshot()
			if n := completions[snap.ID]; n != 1 {
				t.Fatalf("job %s: completion hook ran %d times", snap.ID, n)
			}
			want := map[int]Status{endOK: Succeeded, endError: Failed, endCLIError: Failed, endPanic: Failed}[fj.outcome]
			switch {
			case fj.cancelledFirst:
				want = Cancelled
			case fj.cancelled && snap.Status == Cancelled:
				// Released, then cancelled before run picked the release up.
				want = Cancelled
			}
			if snap.Status != want {
				t.Fatalf("job %s (outcome %d, cancelled %v, first %v) ended %s, want %s", snap.ID, fj.outcome, fj.cancelled, fj.cancelledFirst, snap.Status, want)
			}
			if snap.FinishedAt == nil {
				t.Fatalf("job %s is %s with no finish time", snap.ID, snap.Status)
			}
			if (snap.Status == Failed) != (snap.Error != nil) {
				t.Fatalf("job %s is %s with error %+v", snap.ID, snap.Status, snap.Error)
			}
			if snap.Status == Failed {
				wantKind := map[int]string{endError: "unknown", endCLIError: "unreachable", endPanic: "internal"}[fj.outcome]
				if snap.Error.Kind != wantKind {
					t.Fatalf("job %s failed with kind %q, want %q", snap.ID, snap.Error.Kind, wantKind)
				}
			}

			events, wait := fj.job.EventsSince(0)
			if wait != nil {
				t.Fatalf("job %s is terminal but still offers a wait channel", snap.ID)
			}
			started := false
			for i, e := range events {
				if e.Seq != i+1 {
					t.Fatalf("job %s: event %d has seq %d", snap.ID, i, e.Seq)
				}
				last := i == len(events)-1
				if e.Status.terminal() != last {
					t.Fatalf("job %s: event %d of %d is %s", snap.ID, i+1, len(events), e.Status)
				}
				switch e.Status {
				case Running:
					started = true
				case Queued:
					if started {
						t.Fatalf("job %s went back to queued at event %d", snap.ID, e.Seq)
					}
				}
			}
			if (snap.StartedAt != nil) != started {
				t.Fatalf("job %s: started_at %v but running event seen = %v", snap.ID, snap.StartedAt, started)
			}
			if tail, _ := fj.job.EventsSince(len(events) - 1); len(tail) != 1 {
				t.Fatalf("job %s: EventsSince(%d) returned %d events", snap.ID, len(events)-1, len(tail))
			}
		}
	})
}

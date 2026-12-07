package engine

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// The 429 text is the real failure from run 46734929222 (cleat#4699).
const gradle429 = "Could not resolve org.teavm:teavm-gradle-plugin:0.10.2\n" +
	"Could not GET 'https://repo.maven.apache.org/maven2/org/teavm/teavm-gradle-plugin/0.10.2/teavm-gradle-plugin-0.10.2.pom'. " +
	"Received status code 429 from server: Too Many Requests"

type fakeGradleClock struct {
	t      time.Time
	sleeps []time.Duration
}

func (c *fakeGradleClock) now() time.Time { return c.t }
func (c *fakeGradleClock) sleep(d time.Duration) {
	c.sleeps = append(c.sleeps, d)
	c.t = c.t.Add(d)
}
func (c *fakeGradleClock) total() (sum time.Duration) {
	for _, d := range c.sleeps {
		sum += d
	}
	return
}

func newFakeGradle() (*javaWasmBuilder, *fakeGradleClock) {
	clk := &fakeGradleClock{t: time.Date(2026, 12, 1, 20, 21, 30, 0, time.UTC)}
	return &javaWasmBuilder{now: clk.now, sleep: clk.sleep}, clk
}

func noLog(string, ...any) {}

// scripted returns a run func that answers from outs in order (the last repeats),
// with a nil error only for an out equal to "OK".
func scripted(calls *int, outs ...string) func() ([]byte, error) {
	return func() ([]byte, error) {
		i := *calls
		*calls++
		if i >= len(outs) {
			i = len(outs) - 1
		}
		if outs[i] == "OK" {
			return []byte("BUILD SUCCESSFUL"), nil
		}
		return []byte(outs[i]), fmt.Errorf("exit status 1")
	}
}

func TestTheGradleBuildRidesOutAThrottleOfTheMeasuredLength(t *testing.T) {
	b, clk := newFakeGradle()
	start := clk.t
	calls := 0
	run := func() ([]byte, error) {
		calls++
		if clk.t.Before(start.Add(7*time.Minute + 30*time.Second)) {
			return []byte(gradle429), fmt.Errorf("exit status 1")
		}
		return []byte("OK"), nil
	}
	_, cached, err := b.ensureBuilt(run, time.Time{}, false, noLog)
	if err != nil || cached {
		t.Fatalf("err=%v cached=%v", err, cached)
	}
	if calls != 7 {
		t.Fatalf("calls = %d, want 7", calls)
	}
	want := []time.Duration{15 * time.Second, 30 * time.Second, time.Minute, 2 * time.Minute, 2 * time.Minute, 2 * time.Minute}
	if fmt.Sprint(clk.sleeps) != fmt.Sprint(want) {
		t.Fatalf("sleeps = %v, want %v", clk.sleeps, want)
	}
}

func TestTheGradleBuildGivesUpWhenTheWindowCloses(t *testing.T) {
	b, clk := newFakeGradle()
	calls := 0
	run := func() ([]byte, error) {
		calls++
		return []byte(fmt.Sprintf("attempt-%d %s", calls, gradle429)), fmt.Errorf("exit status 1")
	}
	var logs []string
	out, _, err := b.ensureBuilt(run, time.Time{}, false, func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) })
	if err == nil {
		t.Fatal("want an error")
	}
	if !strings.HasPrefix(string(out), fmt.Sprintf("attempt-%d ", calls)) {
		t.Fatalf("out is not the last attempt's: %q", out)
	}
	if clk.total() != 12*time.Minute {
		t.Fatalf("total sleep = %v, want 12m", clk.total())
	}
	if last := clk.sleeps[len(clk.sleeps)-1]; last != 15*time.Second {
		t.Fatalf("last sleep = %v, want the clipped 15s", last)
	}
	if calls != 10 {
		t.Fatalf("calls = %d, want 10", calls)
	}
	if !strings.Contains(logs[len(logs)-1], "window closed") {
		t.Fatalf("last log line = %q", logs[len(logs)-1])
	}
}

func TestTheGradleBuildWindowIsHalfTheTimeLeftBeforeTheDeadline(t *testing.T) {
	b, clk := newFakeGradle()
	calls := 0
	_, _, err := b.ensureBuilt(scripted(&calls, gradle429), clk.t.Add(10*time.Minute), true, noLog)
	if err == nil {
		t.Fatal("want an error")
	}
	if clk.total() != 5*time.Minute {
		t.Fatalf("total sleep = %v, want 5m", clk.total())
	}
}

func TestTheGradleBuildDoesNotRetryACompileError(t *testing.T) {
	b, clk := newFakeGradle()
	calls := 0
	out, _, err := b.ensureBuilt(scripted(&calls, "error: cannot find symbol\nexit status 1"), time.Time{}, false, noLog)
	if err == nil || calls != 1 || len(clk.sleeps) != 0 || !strings.Contains(string(out), "cannot find symbol") {
		t.Fatalf("calls=%d sleeps=%v err=%v out=%q", calls, clk.sleeps, err, out)
	}
}

func TestTheGradleBuildDoesNotRetryAMissingArtifact(t *testing.T) {
	b, _ := newFakeGradle()
	calls := 0
	_, _, err := b.ensureBuilt(scripted(&calls, "Could not resolve all files for configuration\n> Could not find org.example:nope:1.0."), time.Time{}, false, noLog)
	if err == nil || calls != 1 {
		t.Fatalf("calls=%d err=%v", calls, err)
	}
}

func TestTheGradleBuildDoesNotRetryAForbiddenGet(t *testing.T) {
	b, _ := newFakeGradle()
	calls := 0
	_, _, err := b.ensureBuilt(scripted(&calls, "Could not GET 'https://repo.maven.apache.org/x.pom'. Received status code 403 from server: Forbidden"), time.Time{}, false, noLog)
	if err == nil || calls != 1 {
		t.Fatalf("calls=%d err=%v", calls, err)
	}
}

func TestTheGradleBuildStopsRetryingWhenATransientFailureTurnsReal(t *testing.T) {
	b, clk := newFakeGradle()
	calls := 0
	out, _, err := b.ensureBuilt(scripted(&calls, gradle429, "error: cannot find symbol"), time.Time{}, false, noLog)
	if err == nil || calls != 2 || len(clk.sleeps) != 1 || clk.sleeps[0] != 15*time.Second || string(out) != "error: cannot find symbol" {
		t.Fatalf("calls=%d sleeps=%v err=%v out=%q", calls, clk.sleeps, err, out)
	}
}

func TestTheGradleBuildTreatsAGatewayErrorAsTransient(t *testing.T) {
	b, _ := newFakeGradle()
	calls := 0
	_, _, err := b.ensureBuilt(scripted(&calls, "Received status code 503 from server: Service Unavailable", "OK"), time.Time{}, false, noLog)
	if err != nil || calls != 2 {
		t.Fatalf("calls=%d err=%v", calls, err)
	}
}

func TestTheGradleBuildCachesASuccessOncePerProcess(t *testing.T) {
	b, _ := newFakeGradle()
	var mu sync.Mutex
	calls, fresh, cachedN := 0, 0, 0
	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, cached, err := b.ensureBuilt(func() ([]byte, error) {
				mu.Lock()
				calls++
				mu.Unlock()
				return []byte("OK"), nil
			}, time.Time{}, false, noLog)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				t.Errorf("err = %v", err)
			}
			if cached {
				cachedN++
			} else {
				fresh++
			}
		}()
	}
	wg.Wait()
	if calls != 1 || fresh != 1 || cachedN != 4 {
		t.Fatalf("calls=%d fresh=%d cached=%d", calls, fresh, cachedN)
	}
}

func TestTheGradleBuildNeverCachesAFailure(t *testing.T) {
	b, _ := newFakeGradle()
	c1, c2, c3 := 0, 0, 0
	if _, _, err := b.ensureBuilt(scripted(&c1, "error: cannot find symbol"), time.Time{}, false, noLog); err == nil {
		t.Fatal("caller 1: want an error")
	}
	if _, _, err := b.ensureBuilt(scripted(&c2, "OK"), time.Time{}, false, noLog); err != nil {
		t.Fatalf("caller 2: %v", err)
	}
	_, cached, err := b.ensureBuilt(scripted(&c3, "error: boom"), time.Time{}, false, noLog)
	if err != nil || !cached || c1 != 1 || c2 != 1 || c3 != 0 {
		t.Fatalf("calls %d,%d,%d cached=%v err=%v", c1, c2, c3, cached, err)
	}
}

func TestTheGradleBuildWindowIsSpentOncePerProcess(t *testing.T) {
	b, clk := newFakeGradle()
	c1, c2, c3, c4 := 0, 0, 0, 0
	if _, _, err := b.ensureBuilt(scripted(&c1, gradle429), time.Time{}, false, noLog); err == nil || c1 != 10 || clk.total() != 12*time.Minute {
		t.Fatalf("caller 1: calls=%d sleep=%v err=%v", c1, clk.total(), err)
	}
	n := len(clk.sleeps)
	if _, _, err := b.ensureBuilt(scripted(&c2, gradle429), time.Time{}, false, noLog); err == nil || c2 != 1 || len(clk.sleeps) != n {
		t.Fatalf("caller 2: calls=%d sleeps=%d->%d err=%v", c2, n, len(clk.sleeps), err)
	}
	if _, _, err := b.ensureBuilt(scripted(&c3, "OK"), time.Time{}, false, noLog); err != nil || c3 != 1 {
		t.Fatalf("caller 3: calls=%d err=%v", c3, err)
	}
	if _, cached, err := b.ensureBuilt(scripted(&c4, "OK"), time.Time{}, false, noLog); err != nil || !cached || c4 != 0 {
		t.Fatalf("caller 4: calls=%d cached=%v err=%v", c4, cached, err)
	}
}

// The cap is what bounds a far-off deadline: half of 60m is 30m, and 12m must win.
func TestTheGradleBuildWindowIsCappedWhenTheDeadlineIsFarOff(t *testing.T) {
	b, clk := newFakeGradle()
	calls := 0
	_, _, err := b.ensureBuilt(scripted(&calls, gradle429), clk.t.Add(60*time.Minute), true, noLog)
	if err == nil {
		t.Fatal("want an error")
	}
	if clk.total() != 12*time.Minute {
		t.Fatalf("total sleep = %v, want 12m", clk.total())
	}
}

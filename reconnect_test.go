package main

import (
	"context"
	"io"
	"net/http"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// No listener, TCP sockets or controller. A finite dial script also bounds
// attempts if a regression accidentally removes the wait entirely.
type fakeSubscription struct {
	lifetime  time.Duration
	sendFrame bool
}

func (*fakeSubscription) SetReadLimit(int64)              {}
func (*fakeSubscription) SetReadDeadline(time.Time) error { return nil }
func (*fakeSubscription) Close() error                    { return nil }
func (f *fakeSubscription) ReadMessage() (int, []byte, error) {
	if f.sendFrame {
		f.sendFrame = false
		return 1, []byte(`{"connections":[]}`), nil
	}
	time.Sleep(f.lifetime)
	return 0, nil, io.EOF
}

func TestDisconnectCannotSpin(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := newTestApp(t)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var attempts []time.Time
		a.follow(ctx, "connections", func() (subscription, *http.Response, error) {
			attempts = append(attempts, time.Now())
			if len(attempts) == 9 {
				cancel()
				return nil, nil, context.Canceled
			}
			return &fakeSubscription{}, nil, nil
		})
		if len(attempts) != 9 {
			t.Fatal("did not recover", len(attempts))
		}
		for i, base := range []int{1, 2, 4, 8, 16, 30, 54, 54} {
			checkPause(t, attempts[i+1].Sub(attempts[i]), base)
			if i >= 5 && attempts[i+1].Sub(attempts[i-5]) <= time.Minute {
				t.Fatal("more than six dials per minute")
			}
		}
	})
}

func checkPause(t *testing.T, got time.Duration, baseSeconds int) {
	t.Helper()
	minDelay := time.Duration(baseSeconds) * time.Second
	if got < minDelay || got > min(minDelay+minDelay/5, time.Minute) {
		t.Fatalf("wait %v outside base %v + bounded jitter", got, minDelay)
	}
}

func TestRetryAcrossMixedFailures(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := newTestApp(t)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var before time.Time
		attempts := 0
		a.follow(ctx, "connections", func() (subscription, *http.Response, error) {
			attempts++
			if attempts > 1 {
				checkPause(t, time.Since(before), 1<<(attempts-2))
			}
			before = time.Now()
			switch attempts {
			case 1, 3:
				return nil, &http.Response{StatusCode: 503}, io.ErrUnexpectedEOF
			case 2:
				return &fakeSubscription{sendFrame: true}, nil, nil
			case 4:
				return &fakeSubscription{}, nil, nil
			default:
				cancel()
				return nil, nil, context.Canceled
			}
		})
		if attempts != 5 {
			t.Fatal(attempts)
		}
		var frames, failed, disconnected int
		err := a.store.db.QueryRow(`SELECT sum(state='frame'),sum(state='connect_failed'),sum(state='disconnected') FROM collection_marks`).Scan(&frames, &failed, &disconnected)
		if err != nil || frames != 1 || failed != 2 || disconnected != 2 {
			t.Fatal(frames, failed, disconnected, err)
		}
	})
}

func TestRetryResetRequiresStableSubscription(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := newTestApp(t)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		attempts := 0
		var down time.Time
		a.follow(ctx, "logs", func() (subscription, *http.Response, error) {
			attempts++
			now := time.Now()
			switch attempts {
			case 1:
				down = now
				return nil, nil, io.ErrUnexpectedEOF
			case 2:
				checkPause(t, now.Sub(down), 1)
				down = now.Add(59 * time.Second)
				return &fakeSubscription{lifetime: 59 * time.Second}, nil, nil
			case 3:
				checkPause(t, now.Sub(down), 2)
				down = now.Add(time.Minute)
				return &fakeSubscription{lifetime: time.Minute}, nil, nil
			default:
				// A healthy warning subscription can be silent for the full minute.
				checkPause(t, now.Sub(down), 1)
				cancel()
				return nil, nil, context.Canceled
			}
		})
		if attempts != 4 {
			t.Fatal(attempts)
		}
	})
}

func TestRetryCancellationAndOutageHistory(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := newTestApp(t)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		if _, err := a.store.db.Exec("INSERT INTO collection_marks(ts,run,version,stream,state,records) VALUES(1,'old','old','logs','connect_failed',0)"); err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		attempts := 0
		go a.follow(ctx, "logs", func() (subscription, *http.Response, error) {
			attempts++
			if attempts > 7 {
				cancel()
			}
			return nil, nil, io.EOF
		})
		time.Sleep(80 * time.Second)
		synctest.Wait()
		cancel()
		synctest.Wait()
		if attempts != 7 || time.Since(start) != 80*time.Second {
			t.Fatal("unbounded retry or blocked shutdown", attempts, time.Since(start))
		}
		var failures int
		if err := a.store.db.QueryRow("SELECT count(*) FROM collection_marks WHERE state='connect_failed'").Scan(&failures); err != nil || failures != 2 {
			t.Fatal(failures, err)
		}
	})
}

type quietSubscription struct {
	fakeSubscription
	closed chan struct{}
	once   sync.Once
}

func (q *quietSubscription) ReadMessage() (int, []byte, error) {
	<-q.closed
	return 0, nil, io.EOF
}
func (q *quietSubscription) Close() error {
	q.once.Do(func() { close(q.closed) })
	return nil
}

func TestRetryDoesNotInterruptOtherStream(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := newTestApp(t)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		quiet := &quietSubscription{closed: make(chan struct{})}
		logDials, snapshotDials := 0, 0
		go a.follow(ctx, "logs", func() (subscription, *http.Response, error) {
			logDials++
			if logDials > 1 {
				cancel()
			}
			return quiet, nil, nil
		})
		go a.follow(ctx, "connections", func() (subscription, *http.Response, error) {
			snapshotDials++
			if snapshotDials > 6 {
				cancel()
			}
			return &fakeSubscription{}, nil, nil
		})
		time.Sleep(45 * time.Second)
		synctest.Wait()
		if logDials != 1 || snapshotDials != 6 || !a.states["logs"].Connected || a.states["connections"].Connected {
			t.Fatal(logDials, snapshotDials, a.states)
		}
		cancel()
		synctest.Wait()
		if a.states["logs"].Connected || logDials != 1 || snapshotDials != 6 {
			t.Fatal("collector still running or redialed after cancel")
		}
	})
}

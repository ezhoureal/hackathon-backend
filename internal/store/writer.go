package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"time"
)

// ErrClosed is returned by Submit after Close.
var ErrClosed = errors.New("store: writer closed")

// WriterOptions tunes the writer. Zero values take the defaults.
type WriterOptions struct {
	Linger       time.Duration   // max wait after the first op of a batch; default 5ms
	MaxOps       int             // ops per tx; default 512
	MaxRows      int             // rows per tx; default 20,000 (one larger op still goes alone)
	QueueSize    int             // queued ops; default 4096
	RetryBackoff []time.Duration // waits before each retry of a failed tx; default 50ms, 200ms, 1s (L6)
	OnFatal      func(error)     // after the last retry fails; default slog.Error + os.Exit(1)
	Now          func() time.Time
}

func (o *WriterOptions) defaults() {
	if o.Linger <= 0 {
		o.Linger = 5 * time.Millisecond
	}
	if o.MaxOps <= 0 {
		o.MaxOps = 512
	}
	if o.MaxRows <= 0 {
		o.MaxRows = 20_000
	}
	if o.QueueSize <= 0 {
		o.QueueSize = 4096
	}
	if o.RetryBackoff == nil {
		o.RetryBackoff = []time.Duration{50 * time.Millisecond, 200 * time.Millisecond, time.Second}
	}
	if o.OnFatal == nil {
		o.OnFatal = func(err error) {
			slog.Error("store: commit failed after retries, exiting", "err", err)
			os.Exit(1)
		}
	}
	if o.Now == nil {
		o.Now = time.Now
	}
}

// Writer is the single goroutine that writes to the database (D2): group commit, FIFO order,
// never drops an op, crash-only on persistent failure (L6).
type Writer struct {
	db   *sql.DB
	opts WriterOptions
	in   chan WriteOp
	done chan struct{}

	mu     sync.RWMutex // guards closed vs. sends on in
	closed bool

	// Owned by the run goroutine.
	trim         map[candleKey]int
	lastDetected time.Time

	commits func(ops int) // test hook, called after each commit
}

type candleKey struct{ symbol, interval string }

func newWriter(db *sql.DB, opts WriterOptions) *Writer {
	opts.defaults()
	w := &Writer{
		db:   db,
		opts: opts,
		in:   make(chan WriteOp, opts.QueueSize),
		done: make(chan struct{}),
		trim: make(map[candleKey]int),
	}
	go w.run()
	return w
}

// Submit enqueues op. It blocks while the queue is full and never drops. It returns ctx.Err() only
// if ctx ends before op is enqueued; once enqueued, op.Done (if set) receives exactly once.
func (w *Writer) Submit(ctx context.Context, op WriteOp) error {
	if op.Done != nil && cap(op.Done) < 1 {
		return errors.New("store: WriteOp.Done must be buffered")
	}
	w.mu.RLock()
	defer w.mu.RUnlock()
	if w.closed {
		return ErrClosed
	}
	select {
	case w.in <- op:
		return nil
	default:
	}
	start := time.Now()
	defer func() {
		if d := time.Since(start); d > 100*time.Millisecond {
			slog.Warn("store: writer queue full, Submit blocked", "waited", d)
		}
	}()
	select {
	case w.in <- op:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// SubmitWait submits op with FlushNow and waits for its commit. The wait has no timeout: Done is
// guaranteed (commit, or the error just before the process exits).
func (w *Writer) SubmitWait(ctx context.Context, op WriteOp) error {
	op.FlushNow = true
	op.Done = make(chan error, 1)
	if err := w.Submit(ctx, op); err != nil {
		return err
	}
	return <-op.Done
}

// Close stops intake, commits everything queued and waits for the goroutine to exit.
func (w *Writer) Close() {
	w.mu.Lock()
	if !w.closed {
		w.closed = true
		close(w.in)
	}
	w.mu.Unlock()
	<-w.done
}

func (w *Writer) run() {
	defer close(w.done)
	var carry *WriteOp
	for {
		var first WriteOp
		if carry != nil {
			first, carry = *carry, nil
		} else {
			op, ok := <-w.in
			if !ok {
				return
			}
			first = op
		}
		batch, next := w.collect(first)
		carry = next
		w.commit(batch)
	}
}

// collect gathers ops after first until Linger passes, a FlushNow op arrives (then it drains what
// is already queued), the caps are reached, or the queue closes. An op that would exceed the caps
// is returned as carry for the next batch.
func (w *Writer) collect(first WriteOp) (batch []WriteOp, carry *WriteOp) {
	batch = []WriteOp{first}
	rows := first.rows()
	flush := first.FlushNow
	fits := func(op *WriteOp) bool {
		return len(batch) < w.opts.MaxOps && rows+op.rows() <= w.opts.MaxRows
	}
	var timer <-chan time.Time
	if !flush {
		t := time.NewTimer(w.opts.Linger)
		defer t.Stop()
		timer = t.C
	}
	for !flush {
		select {
		case op, ok := <-w.in:
			if !ok {
				return batch, nil
			}
			if !fits(&op) {
				return batch, &op
			}
			batch = append(batch, op)
			rows += op.rows()
			flush = op.FlushNow
		case <-timer:
			return batch, nil
		}
	}
	for {
		select {
		case op, ok := <-w.in:
			if !ok {
				return batch, nil
			}
			if !fits(&op) {
				return batch, &op
			}
			batch = append(batch, op)
			rows += op.rows()
		default:
			return batch, nil
		}
	}
}

func (w *Writer) commit(batch []WriteOp) {
	var err error
	for attempt := 0; ; attempt++ {
		if err = w.tryCommit(batch); err == nil {
			break
		}
		if attempt >= len(w.opts.RetryBackoff) {
			break
		}
		slog.Warn("store: commit failed, retrying", "attempt", attempt+1, "err", err)
		time.Sleep(w.opts.RetryBackoff[attempt])
	}
	for _, op := range batch {
		if op.Done != nil {
			op.Done <- err
		}
	}
	if err != nil {
		w.opts.OnFatal(fmt.Errorf("store: commit of %d ops: %w", len(batch), err))
		return
	}
	if w.commits != nil {
		w.commits(len(batch))
	}
}

func (w *Writer) tryCommit(batch []WriteOp) error {
	ctx := context.Background() // a commit is never cancelled by a caller
	tx, err := w.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	// L7: one detected_at per transaction, taken just before the writes and the commit, and kept
	// monotonic so a since= poller never sees a later commit with an earlier detected_at.
	detected := w.opts.Now().UTC()
	if !detected.After(w.lastDetected) {
		detected = w.lastDetected.Add(time.Microsecond)
	}

	a := &applier{tx: tx, stmts: map[string]*sql.Stmt{}, detected: toNanos(detected), touched: map[candleKey]int{}}
	for i := range batch {
		if err := a.apply(ctx, &batch[i]); err != nil {
			return err
		}
	}
	for key, n := range a.touched {
		if w.trim[key]+n >= trimEvery {
			if err := a.trimCandles(ctx, key); err != nil {
				return err
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	w.lastDetected = detected
	for key, n := range a.touched {
		if w.trim[key]+n >= trimEvery {
			w.trim[key] = 0
		} else {
			w.trim[key] += n
		}
	}
	return nil
}

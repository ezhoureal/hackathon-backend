// Package store owns the SQLite file: schema, migrations, the single writer goroutine and the
// boot loaders. It imports nothing from app/; domain packages convert to and from its row types.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"

	_ "modernc.org/sqlite" // driver "sqlite"
)

// Store holds two handles on one file: a single-connection write handle owned by Writer, and a
// read-only pool (WAL lets readers run concurrently with the writer).
type Store struct {
	Read   *sql.DB
	Writer *Writer
	write  *sql.DB
}

// Open opens (creating if needed) the database at path, applies migrations and starts the writer.
func Open(ctx context.Context, path string, opts WriterOptions) (*Store, error) {
	write, err := sql.Open("sqlite", dsn(path, false))
	if err != nil {
		return nil, fmt.Errorf("open write handle: %w", err)
	}
	write.SetMaxOpenConns(1)
	if err := migrate(ctx, write); err != nil {
		_ = write.Close()
		return nil, err
	}
	read, err := sql.Open("sqlite", dsn(path, true))
	if err != nil {
		_ = write.Close()
		return nil, fmt.Errorf("open read handle: %w", err)
	}
	read.SetMaxOpenConns(8)
	if err := read.PingContext(ctx); err != nil {
		_ = write.Close()
		_ = read.Close()
		return nil, fmt.Errorf("ping read handle: %w", err)
	}
	return &Store{Read: read, Writer: newWriter(write, opts), write: write}, nil
}

// Close stops accepting writes, commits everything queued, and closes both handles.
func (s *Store) Close() error {
	s.Writer.Close()
	return errors.Join(s.write.Close(), s.Read.Close())
}

func dsn(path string, readOnly bool) string {
	q := url.Values{}
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "synchronous(NORMAL)")
	q.Add("_pragma", "foreign_keys(OFF)")
	if readOnly {
		q.Add("_pragma", "query_only(1)")
	} else {
		q.Set("_txlock", "immediate")
	}
	return "file:" + path + "?" + q.Encode()
}

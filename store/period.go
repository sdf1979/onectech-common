package store

import (
	"database/sql"
	"errors"
	"time"
)

const createPeriodTable = `
	CREATE TABLE IF NOT EXISTS analysis_period (
		id INTEGER PRIMARY KEY CHECK (id = 1),
		start_us INTEGER NOT NULL,
		end_us INTEGER NOT NULL
	);
`

// SavePeriod сохраняет границы всех прочитанных событий в текущей транзакции.
func (s *Store) SavePeriod(start, end time.Time) error {
	if start.IsZero() || end.IsZero() {
		return nil
	}
	_, err := s.tx.Exec(`
		INSERT INTO analysis_period (id, start_us, end_us) VALUES (1, ?, ?)
	`, start.UnixMicro(), end.UnixMicro())
	return err
}

// Period читает границы периода в местном времени, как при разборе журнала.
func (s *Store) Period() (time.Time, time.Time, error) {
	var exists bool
	err := s.db.QueryRow(`
		SELECT EXISTS (
			SELECT 1 FROM main.sqlite_schema WHERE type = 'table' AND name = 'analysis_period'
		)
	`).Scan(&exists)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	if !exists {
		return time.Time{}, time.Time{}, nil
	}

	var start, end int64
	err = s.db.QueryRow(`SELECT start_us, end_us FROM analysis_period WHERE id = 1`).Scan(&start, &end)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	return time.UnixMicro(start).Local(), time.UnixMicro(end).Local(), nil
}

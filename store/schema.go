package store

func (s *Store) initTables() error {
	query := `
    DROP TABLE IF EXISTS strings;
	DROP TABLE IF EXISTS ttimeout;
	DROP TABLE IF EXISTS tdeadlock;
	DROP TABLE IF EXISTS tlock;
	DROP TABLE IF EXISTS sdbl;
	DROP TABLE IF EXISTS analysis_period;
	DROP TABLE IF EXISTS calls;
	DROP TABLE IF EXISTS contexts;
	DROP TABLE IF EXISTS exceptions;
	` + createPeriodTable + `
	CREATE TABLE IF NOT EXISTS strings (hash INTEGER PRIMARY KEY, data TEXT NOT NULL) WITHOUT ROWID;
	CREATE TABLE calls (
		id INTEGER PRIMARY KEY,
		event_time INTEGER NOT NULL,
		os_thread TEXT NOT NULL,
		t_connectid TEXT NOT NULL,
		session_id TEXT NOT NULL,
		p_process_name TEXT NOT NULL,
		hash_context INTEGER,
		hash_method INTEGER,
		duration INTEGER NOT NULL,
		cpu_time INTEGER NOT NULL,
		memory_peak INTEGER NOT NULL
	);
	CREATE TABLE contexts (
		id INTEGER PRIMARY KEY,
		event_time INTEGER NOT NULL,
		os_thread TEXT NOT NULL,
		t_connectid TEXT NOT NULL,
		session_id TEXT NOT NULL,
		hash_context INTEGER NOT NULL
	);
	CREATE TABLE exceptions (
		id INTEGER PRIMARY KEY,
		event_time INTEGER NOT NULL,
		os_thread TEXT NOT NULL,
		t_connectid TEXT NOT NULL,
		session_id TEXT NOT NULL,
		p_process_name TEXT NOT NULL,
		exception TEXT NOT NULL,
		level TEXT,
		usr TEXT NOT NULL,
		hash_context INTEGER,
		descr TEXT NOT NULL,
		descr_normalized TEXT
	);
	CREATE TABLE IF NOT EXISTS hash_queries (
		hash INTEGER PRIMARY KEY,
		data TEXT,
		digest TEXT
	) WITHOUT ROWID;
	CREATE TABLE IF NOT EXISTS ttimeout (
		id INTEGER PRIMARY KEY,
        event_time INTEGER NOT NULL,
		p_process_name TEXT NOT NULL,
		os_thread INTEGER NOT NULL,
		t_connectid INTEGER NOT NULL,
		wait_connections TEXT NOT NULL,
        hash_context INTEGER NOT NULL
    );
	CREATE TABLE IF NOT EXISTS tdeadlock (
		id INTEGER PRIMARY KEY,
        event_time INTEGER NOT NULL,
		p_process_name TEXT NOT NULL,
		os_thread INTEGER NOT NULL,
		t_connectid INTEGER NOT NULL,
		deadlock_connection_intersections INTEGER NOT NULL,
        hash_context INTEGER NOT NULL
    );
	CREATE TABLE IF NOT EXISTS tlock (
		id INTEGER PRIMARY KEY,
        event_time INTEGER NOT NULL,
		duration INTEGER NOT NULL,
		p_process_name TEXT NOT NULL,
		os_thread INTEGER NOT NULL,
		t_connectid INTEGER NOT NULL,
		regions INTEGER NOT NULL,
		locks INTEGER NOT NULL,
		wait_connections TEXT NOT NULL,
        hash_context INTEGER NOT NULL
    );
	CREATE TABLE IF NOT EXISTS queries (
		id INTEGER PRIMARY KEY,
		event_time INTEGER,
		duration INTEGER,
		p_process_name TEXT,
		os_thread INTEGER,
		t_connectionid INTEGER,
		hash_query INTEGER,
		hash_context INTEGER,
		dbpid INTEGER,
		rows_count INTEGER NOT NULL DEFAULT 0
	);
	CREATE TABLE IF NOT EXISTS dblock (
		id INTEGER PRIMARY KEY,
		event_time INTEGER NOT NULL,
		p_process_name TEXT NOT NULL,
		os_thread INTEGER NOT NULL,
		t_connectid INTEGER NOT NULL,
		dbpid INTEGER NOT NULL,
		hash_context INTEGER NOT NULL,
		descr TEXT NOT NULL
	);
	CREATE TABLE IF NOT EXISTS dbdeadlock (
		id INTEGER PRIMARY KEY,
		event_time INTEGER NOT NULL,
		p_process_name TEXT NOT NULL,
		os_thread INTEGER NOT NULL,
		t_connectid INTEGER NOT NULL,
		dbpid INTEGER NOT NULL,
		hash_context INTEGER NOT NULL,
		descr TEXT NOT NULL
	);
	CREATE TABLE IF NOT EXISTS sdbl (
		id INTEGER PRIMARY KEY,
        event_time INTEGER NOT NULL,
		p_process_name TEXT NOT NULL,
		os_thread INTEGER NOT NULL,
		t_connectid INTEGER NOT NULL,
		func INTEGER NOT NULL,
		hash_context INTEGER NOT NULL
    );
    `
	_, err := s.db.Exec(query)
	return err
}

func (s *Store) createCallIndexes() error {
	_, err := s.db.Exec(`
		CREATE INDEX idx_calls_pending ON calls (os_thread, t_connectid, session_id, event_time, id)
			WHERE hash_context IS NULL;
		CREATE INDEX idx_contexts ON contexts (os_thread, t_connectid, session_id, event_time, id);
		CREATE INDEX idx_exceptions_pending ON exceptions (os_thread, t_connectid, session_id, event_time, id)
			WHERE hash_context IS NULL AND usr <> '';
	`)
	return err
}

func (s *Store) createIndexes() error {
	queries := []string{
		`CREATE INDEX IF NOT EXISTS idx_ttimeout ON ttimeout (t_connectid, os_thread, p_process_name, event_time);`,
		`CREATE INDEX IF NOT EXISTS idx_tlock ON tlock (t_connectid, os_thread, p_process_name, event_time);`,
		`CREATE INDEX IF NOT EXISTS idx_tlock_wait ON tlock (t_connectid, p_process_name, wait_connections, event_time) WHERE wait_connections <> '';`,
		`CREATE INDEX IF NOT EXISTS idx_dblock ON dblock (event_time);`,
		`CREATE INDEX IF NOT EXISTS idx_dbdeadlock ON dbdeadlock (event_time);`,
		`CREATE INDEX IF NOT EXISTS idx_sdbl ON sdbl (t_connectid, p_process_name, event_time);`,
		`CREATE INDEX IF NOT EXISTS idx_queries ON queries (t_connectionid, os_thread, p_process_name, event_time);`,
		`CREATE INDEX IF NOT EXISTS idx_queries_dbpid_event_time ON queries (dbpid, event_time);`,
	}
	for _, q := range queries {
		if _, err := s.db.Exec(q); err != nil {
			return err
		}
	}
	return nil
}

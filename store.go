package onectechcommon

import (
	"database/sql"
	"errors"
	"fmt"
	"hash/crc64"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unsafe"

	agg "github.com/sdf1979/onectech-common/aggregator"
	_ "modernc.org/sqlite"
)

const defaultAnalysisDBPath = "tmp.db"

// DeadlockPairSeparator разделяет значения жертвы и источника в дереве взаимоблокировок.
const DeadlockPairSeparator = "\x1f"

type Store struct {
	db            *sql.DB
	dbPath        string
	dbOpen        bool
	readOnly      bool
	tx            *sql.Tx
	crc64Table    *crc64.Table
	cache         map[int64]string
	batchSize     int64
	countSave     int64
	node          *Node
	nodeTdeadlock *Node

	txOpen              bool
	stmtInsertString    *sql.Stmt
	stmtInsertTtimeout  *sql.Stmt
	stmtInsertTdeadlock *sql.Stmt
	stmtInsertTlock     *sql.Stmt
	stmtInsertSdbl      *sql.Stmt
}

type ttimeout struct {
	ID              int64
	EventTime       int64
	ProcessName     string
	OSThread        int64
	ConnectID       int64
	WaitConnections string
	HashContext     int64
}

type tdeadlock struct {
	ID                      int64
	EventTime               int64
	ProcessName             string
	OSThread                int64
	ConnectID               int64
	ConnectionIntersections string
	Context                 string
}

type tlock struct {
	ID              int64
	EventTime       int64
	Duration        int64
	ProcessName     string
	OSThread        int64
	ConnectID       int64
	Regions         string
	Locks           string
	WaitConnections string
	HashContext     int64
}

func (tl tlock) regionsWithLockTypes() string {
	fields := strings.FieldsFunc(tl.Locks, func(r rune) bool {
		return r == ',' || unicode.IsSpace(r)
	})
	lockTypes := make(map[string]string)
	for i := 1; i < len(fields); i++ {
		switch fields[i] {
		case SHARED, EXCLUSIVE:
			lockTypes[fields[i-1]] = fields[i]
		}
	}

	var result []string
	for region := range strings.SplitSeq(tl.Regions, ",") {
		region = strings.TrimSpace(region)
		if region == "" {
			continue
		}
		lockType, ok := lockTypes[region]
		if !ok {
			lockType = "Unknow"
		}
		result = append(result, region+" "+lockType)
	}
	return strings.Join(result, ", ")
}

type sdbl struct {
	ID          int64
	EventTime   int64
	ProcessName string
	OSThread    int64
	ConnectID   int64
	Func        string
	HashContext int64
}

type blockedDataRegion struct {
	region   string
	lockType string
	data     []map[string]string
}

func newBlockedDataRegion(data string) *blockedDataRegion {
	const spaces = " \t\r\n"
	const separators = spaces + ","
	readWord := func(input string) (word, rest string) {
		end := strings.IndexAny(input, separators)
		if end < 0 {
			return input, ""
		}
		return input[:end], strings.TrimLeft(input[end:], spaces)
	}

	b := &blockedDataRegion{
		data: make([]map[string]string, 0),
	}
	rest := strings.TrimLeft(data, spaces)
	for {
		region, tail := readWord(rest)
		mode, tail := readWord(tail)
		if region == "" || mode == "" {
			panic(fmt.Sprintf("newBlockedDataRegion: expected region and lock mode at %q", rest))
		}

		fields := make(map[string]string)
		rest = tail
		for rest != "" && rest[0] != ',' {
			equal := strings.IndexAny(rest, separators+"=")
			if equal <= 0 || rest[equal] != '=' {
				panic(fmt.Sprintf("newBlockedDataRegion: expected field name and '=' at %q", rest))
			}

			name, value := rest[:equal], rest[equal+1:]
			end, ok := lockValueEnd(value, separators)
			if !ok {
				panic(fmt.Sprintf("newBlockedDataRegion: unclosed quote in field %q: %q", name, value))
			}
			tail = value[end:]
			rest = strings.TrimLeft(tail, spaces)
			if tail != "" && tail[0] != ',' && tail == rest {
				panic(fmt.Sprintf("newBlockedDataRegion: expected a separator after field %q at %q", name, tail))
			}
			fields[name] = value[:end]
		}

		b.region = region
		b.lockType = mode
		b.data = append(b.data, fields)
		if rest == "" {
			return b
		}
		rest = strings.TrimLeft(rest[1:], spaces)
	}
}

// lockValueEnd preserves the original value, including any quotes and escapes.
func lockValueEnd(value, separators string) (int, bool) {
	unescaped := strings.TrimLeft(value, "\\")
	if unescaped == "" || (unescaped[0] != '"' && unescaped[0] != '\'') {
		if end := strings.IndexAny(value, separators); end >= 0 {
			return end, true
		}
		return len(value), true
	}

	quote := unescaped[0]
	escapeWidth := len(value) - len(unescaped)
	start := escapeWidth + 1
	delimiter := value[:start]
	for i := start; i < len(value); i++ {
		if value[i] != quote {
			continue
		}
		backslashes := 0
		for j := i - 1; j >= start && value[j] == '\\'; j-- {
			backslashes++
		}
		if escapeWidth == 0 && backslashes%2 != 0 || escapeWidth > 0 && backslashes != escapeWidth {
			continue
		}
		if strings.HasPrefix(value[i+1:], delimiter) {
			i += len(delimiter)
			continue
		}
		return i + 1, true
	}
	return 0, false
}

type blockedData struct {
	data map[string]*blockedDataRegion
}

func newBlockedData(tl tlock) *blockedData {
	bd := &blockedData{
		data: make(map[string]*blockedDataRegion),
	}

	regions := []struct {
		region   string
		idxStart int
		idxEnd   int
	}{}

	// Расчет начального и завершающего индекса в Locks по регионам блокировки
	for reg := range strings.SplitSeq(tl.Regions, ",") {
		regions = append(regions, struct {
			region   string
			idxStart int
			idxEnd   int
		}{reg, strings.Index(tl.Locks, reg), 0})
	}
	sort.Slice(regions, func(i, j int) bool {
		return regions[i].idxStart < regions[j].idxStart
	})
	for i := 0; i < len(regions)-1; i++ {
		regions[i].idxEnd = regions[i+1].idxStart - 1
	}
	regions[len(regions)-1].idxEnd = len(tl.Locks)

	// Обход регионов с получением заблокированных данных
	for _, reg := range regions {
		blockedDataRegion := newBlockedDataRegion(tl.Locks[reg.idxStart:reg.idxEnd])
		bd.data[reg.region] = blockedDataRegion
	}

	return bd
}

func (bdVictim *blockedData) isBlocked(bdSource *blockedData) bool {
	for _, bdrVictim := range bdVictim.data {
		bdrSource, ok := bdSource.data[bdrVictim.region]
		if !ok {
			continue
		}
		if bdrVictim.lockType == SHARED && bdrSource.lockType == SHARED {
			continue
		}

		for _, dVictim := range bdrVictim.data {
			for _, dSource := range bdrSource.data {
				numberMatches := 0
				for keyVictim, valueVictim := range dVictim {
					valueSource, ok := dSource[keyVictim]
					if !ok {
						return true
					}
					if valueVictim == valueSource {
						numberMatches++
					}
				}
				if numberMatches == len(dVictim) {
					return true
				}
			}
		}

		for _, dVictim := range bdrVictim.data {
			for _, dSource := range bdrSource.data {
				numberMatches := 0
				for keyVictim, valueVictim := range dVictim {
					valueSource, ok := dSource[keyVictim]
					if !ok {
						return true
					}
					if valueVictim == valueSource {
						numberMatches++
					}
				}
				if numberMatches == len(dVictim) {
					return true
				}
			}
		}
	}
	return false
}

func NewStore() *Store {
	return &Store{
		crc64Table: crc64.MakeTable(crc64.ECMA),
		cache:      make(map[int64]string),
		batchSize:  100000,
	}
}

// AnalysisDBExists проверяет наличие файла базы анализа в рабочем каталоге.
func AnalysisDBExists() (bool, error) {
	info, err := os.Stat(defaultAnalysisDBPath)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() {
		return false, fmt.Errorf("%q is not a regular file", defaultAnalysisDBPath)
	}
	return true, nil
}

func (s *Store) OpenNew() error {
	if err := s.open(); err != nil {
		return fmt.Errorf("error open database: %w", err)
	}
	if err := s.initTables(); err != nil {
		return fmt.Errorf("error init tables: %w", err)
	}
	if err := s.openTran(); err != nil {
		return fmt.Errorf("error open transaction: %w", err)
	}
	s.txOpen = true
	return nil
}

func (s *Store) Open() error {
	open := s.open
	if s.readOnly {
		open = s.openReadOnly
	}
	if err := open(); err != nil {
		return fmt.Errorf("error open database: %w", err)
	}
	return nil
}

func (s *Store) Close() {
	var closeErr error

	if s.txOpen {
		s.txOpen = false
		if err := s.commitTran(); err != nil {
			closeErr = fmt.Errorf("commit store transaction: %w", err)
		}
	}

	if closeErr == nil && !s.readOnly {
		if err := s.createIndexes(); err != nil {
			closeErr = fmt.Errorf("create store indexes: %w", err)
		}
	}

	if err := s.db.Close(); err != nil {
		closeErr = errors.Join(closeErr, fmt.Errorf("close store database: %w", err))
	} else {
		s.dbOpen = false
	}

	if closeErr != nil {
		panic(closeErr)
	}
}

// RemoveFile удаляет файл базы после закрытия соединения.
func (s *Store) RemoveFile() error {
	if s.dbOpen {
		return errors.New("close store database before removing its file")
	}
	if s.dbPath == "" {
		return nil
	}
	if err := os.Remove(s.dbPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove store database: %w", err)
	}
	s.dbPath = ""
	return nil
}

func (s *Store) SaveEvent(event *EventLog) {
	if s.countSave >= s.batchSize {
		if err := s.commitTran(); err != nil {
			defLog.Errf("Error commit transaction: %v", err)
		}
		if err := s.openTran(); err != nil {
			defLog.Errf("Error open transaction: %v", err)
		}
		s.countSave = 0
	}

	switch event.Name() {
	case TLOCK:
		if event.Value(ALREADY_LOCKED) == TRUE {
			return
		}
		s.saveTlock(event)
		s.countSave++
	case TTIMEOUT:
		s.saveTtimeout(event)
		s.countSave++
	case TDEADLOCK:
		s.saveTdeadlock(event)
		s.countSave++
	case SDBL:
		s.saveSsbl(event)
		s.countSave++
	}
}

func (s *Store) TtimeoutAnalysis() error {

	s.node = NewNode(&agg.Counter{})

	ttimeouts, err := s.ttimeouts()
	if err != nil {
		return err
	}

	for _, ttimeoutVictim := range ttimeouts {

		tlVictim, err := s.victimTlock(ttimeoutVictim)
		if err != nil {
			continue
		}

		slSource, err := s.sourceTransactionBlocking(tlVictim)
		if err != nil {
			continue
		}

		tlSource, err := s.sourceTlock(tlVictim, slSource)
		if err != nil {
			continue
		}

		s.investigateTtimeout(tlVictim, tlSource)
	}

	return nil
}

func (s *Store) TdeadlockAnalysis() error {

	s.nodeTdeadlock = NewNode(&agg.Counter{})

	tdeadlocks, err := s.tdeadlocks()
	if err != nil {
		return err
	}

	for _, td := range tdeadlocks {
		victimID := strconv.FormatInt(td.ConnectID, 10)
		var secondID string
		for line := range strings.SplitSeq(td.ConnectionIntersections, "\n") {
			fields := strings.Fields(line)
			if len(fields) < 2 {
				continue
			}
			if fields[0] == victimID {
				secondID = fields[1]
				break
			}
			if fields[1] == victimID {
				secondID = fields[0]
				break
			}
		}

		secondConnectID, err := strconv.ParseInt(secondID, 10, 64)
		if err != nil || secondConnectID == td.ConnectID {
			continue
		}

		tlVictimSecond, err := s.secondTlock(td, td.ConnectID, secondConnectID, &td.OSThread)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return fmt.Errorf("find victim TLOCK for TDEADLOCK %d: %w", td.ID, err)
		}

		tlSecond, err := s.secondTlock(td, secondConnectID, td.ConnectID, nil)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return fmt.Errorf("find other connection TLOCK for TDEADLOCK %d: %w", td.ID, err)
		}

		startTranVictim, err := s.transactionStart(tlVictimSecond)
		if err != nil {
			return fmt.Errorf("find victim transaction start for TDEADLOCK %d: %w", td.ID, err)
		}

		startTran, err := s.transactionStart(tlSecond)
		if err != nil {
			return fmt.Errorf("find other connection transaction start for TDEADLOCK %d: %w", td.ID, err)
		}

		tlVictimFirst, err := s.firstTlock(tlVictimSecond, tlSecond, startTranVictim.EventTime, tlVictimSecond.EventTime)
		if err != nil {
			return fmt.Errorf("find first victim TLOCK for TDEADLOCK %d: %w", td.ID, err)
		}

		tlFirst, err := s.firstTlock(tlSecond, tlVictimSecond, startTran.EventTime, tlSecond.EventTime)
		if err != nil {
			return fmt.Errorf("find first TLOCK of other connection for TDEADLOCK %d: %w", td.ID, err)
		}

		tlVictimSecondContext, _ := s.digest(tlVictimSecond.HashContext)
		tlSecondContext, _ := s.digest(tlSecond.HashContext)
		tlVictimFirstContext, _ := s.digest(tlVictimFirst.HashContext)
		tlFirstContext, _ := s.digest(tlFirst.HashContext)

		s.nodeTdeadlock.Insert([]string{
			td.ProcessName,
			tlVictimSecond.regionsWithLockTypes() + DeadlockPairSeparator + tlSecond.regionsWithLockTypes(),
			tlVictimSecondContext + DeadlockPairSeparator + tlSecondContext,
			tlVictimFirst.regionsWithLockTypes() + DeadlockPairSeparator + tlFirst.regionsWithLockTypes(),
			tlVictimFirstContext + DeadlockPairSeparator + tlFirstContext,
		}, agg.UpdateContext{Count: 1})
	}

	return nil
}

func (s *Store) investigateTtimeout(tlVictim tlock, tlSource []tlock) {

	posComma := strings.Index(tlVictim.WaitConnections, ",")
	if posComma != -1 {
		panic(fmt.Sprintf("WaitConnections=%s", tlVictim.WaitConnections))
	}

	bdVictim := newBlockedData(tlVictim)
	isAllBlocked := 0
	for _, tl := range tlSource {
		bdSource := newBlockedData(tl)
		isBlocked := bdVictim.isBlocked(bdSource)
		if isBlocked {
			contextVictim, _ := s.digest(tlVictim.HashContext)
			contextSource, _ := s.digest(tl.HashContext)
			s.node.Insert([]string{tlVictim.ProcessName, tlVictim.regionsWithLockTypes(), contextVictim, tl.regionsWithLockTypes(), contextSource}, agg.UpdateContext{Count: 1})
			isAllBlocked++
		}
	}
	if isAllBlocked == 0 || isAllBlocked > 1 {
		//TODO подумать что делать в случае, если виновник не найден или два виновника
	}
}

func (s *Store) ttimeouts() ([]ttimeout, error) {
	rows, err := s.db.Query(`
        SELECT id, event_time, p_process_name, os_thread, t_connectid, wait_connections, hash_context
        FROM ttimeout
        ORDER BY event_time
    `)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var timeouts []ttimeout
	for rows.Next() {
		var tt ttimeout
		err := rows.Scan(
			&tt.ID,
			&tt.EventTime,
			&tt.ProcessName,
			&tt.OSThread,
			&tt.ConnectID,
			&tt.WaitConnections,
			&tt.HashContext,
		)
		if err != nil {
			return nil, err
		}
		timeouts = append(timeouts, tt)
	}

	if err = rows.Err(); err != nil {
		return nil, err
	}
	return timeouts, nil
}

func (s *Store) tdeadlocks() ([]tdeadlock, error) {
	rows, err := s.db.Query(`
        SELECT td.id, td.event_time, td.p_process_name, td.os_thread, td.t_connectid,
               COALESCE(intersections.data, '') AS deadlock_connection_intersections,
               COALESCE(ctx.data, '') AS context
        FROM tdeadlock AS td
        LEFT JOIN strings AS intersections ON intersections.hash = td.deadlock_connection_intersections
        LEFT JOIN strings AS ctx ON ctx.hash = td.hash_context
        ORDER BY td.event_time
    `)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var deadlocks []tdeadlock
	for rows.Next() {
		var td tdeadlock
		err := rows.Scan(
			&td.ID,
			&td.EventTime,
			&td.ProcessName,
			&td.OSThread,
			&td.ConnectID,
			&td.ConnectionIntersections,
			&td.Context,
		)
		if err != nil {
			return nil, err
		}
		deadlocks = append(deadlocks, td)
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}
	return deadlocks, nil
}

func (s *Store) secondTlock(td tdeadlock, connectID, waitConnectID int64, osThread *int64) (tlock, error) {
	var tl tlock
	row := s.db.QueryRow(`
        SELECT id, event_time, duration, p_process_name, os_thread, t_connectid, regions, locks, wait_connections, hash_context
        FROM tlock
        WHERE t_connectid = ? AND wait_connections = ? AND p_process_name = ? AND event_time >= ?
          AND os_thread = COALESCE(?, os_thread)
        ORDER BY event_time, id
        LIMIT 1
    `, connectID, strconv.FormatInt(waitConnectID, 10), td.ProcessName, td.EventTime, osThread)

	err := row.Scan(
		&tl.ID,
		&tl.EventTime,
		&tl.Duration,
		&tl.ProcessName,
		&tl.OSThread,
		&tl.ConnectID,
		&tl.Regions,
		&tl.Locks,
		&tl.WaitConnections,
		&tl.HashContext,
	)
	return tl, err
}

func (s *Store) firstTlock(participant, waiting tlock, startTime, endTime int64) (tlock, error) {
	if waiting.Regions == "" || waiting.Locks == "" {
		return tlock{}, nil
	}
	waitingData := newBlockedData(waiting)

	rows, err := s.db.Query(`
        SELECT id, event_time, duration, p_process_name, os_thread, t_connectid, regions, locks, wait_connections, hash_context
        FROM tlock
        WHERE t_connectid = ? AND os_thread = ? AND p_process_name = ?
          AND event_time >= ? AND event_time < ?
        ORDER BY event_time, id
    `, participant.ConnectID, participant.OSThread, participant.ProcessName, startTime, endTime)
	if err != nil {
		return tlock{}, err
	}
	defer rows.Close()

	for rows.Next() {
		var tl tlock
		err := rows.Scan(
			&tl.ID,
			&tl.EventTime,
			&tl.Duration,
			&tl.ProcessName,
			&tl.OSThread,
			&tl.ConnectID,
			&tl.Regions,
			&tl.Locks,
			&tl.WaitConnections,
			&tl.HashContext,
		)
		if err != nil {
			return tlock{}, err
		}
		if tl.Regions != "" && tl.Locks != "" && waitingData.isBlocked(newBlockedData(tl)) {
			return tl, nil
		}
	}
	return tlock{}, rows.Err()
}

func (s *Store) victimTlock(tt ttimeout) (tlock, error) {
	var tl tlock
	row := s.db.QueryRow(`
        SELECT id, event_time, duration, p_process_name, os_thread, t_connectid, regions, locks, wait_connections, hash_context
        FROM tlock
        WHERE os_thread = ? AND t_connectid = ? AND p_process_name = ? AND event_time >= ?
		ORDER BY event_time
        LIMIT 1
    `, tt.OSThread, tt.ConnectID, tt.ProcessName, tt.EventTime)

	err := row.Scan(
		&tl.ID,
		&tl.EventTime,
		&tl.Duration,
		&tl.ProcessName,
		&tl.OSThread,
		&tl.ConnectID,
		&tl.Regions,
		&tl.Locks,
		&tl.WaitConnections,
		&tl.HashContext,
	)
	if err != nil {
		return tl, err
	}
	return tl, nil
}

func (s *Store) transactionStart(tl tlock) (sdbl, error) {
	var sl sdbl

	row := s.db.QueryRow(`
        SELECT id, event_time, p_process_name, os_thread, t_connectid, func, hash_context
        FROM sdbl
        WHERE t_connectid = ? AND os_thread = ? AND p_process_name = ?
          AND func = ? AND event_time < ?
        ORDER BY event_time DESC, id DESC
        LIMIT 1
    `, tl.ConnectID, tl.OSThread, tl.ProcessName, BEGIN_TRANSACTION, tl.EventTime)

	err := row.Scan(
		&sl.ID,
		&sl.EventTime,
		&sl.ProcessName,
		&sl.OSThread,
		&sl.ConnectID,
		&sl.Func,
		&sl.HashContext,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return sdbl{}, nil
	}
	return sl, err
}

func (s *Store) sourceTransactionBlocking(tl tlock) (sdbl, error) {
	var sl sdbl
	row := s.db.QueryRow(`
        SELECT id, event_time, p_process_name, os_thread, t_connectid, func, hash_context
        FROM sdbl
        WHERE t_connectid = ? AND p_process_name = ? AND func = ? AND event_time <= ?
		ORDER BY event_time DESC
        LIMIT 1
    `, tl.WaitConnections, tl.ProcessName, BEGIN_TRANSACTION, tl.EventTime-tl.Duration)

	err := row.Scan(
		&sl.ID,
		&sl.EventTime,
		&sl.ProcessName,
		&sl.OSThread,
		&sl.ConnectID,
		&sl.Func,
		&sl.HashContext,
	)
	if err != nil {
		return sl, err
	}
	return sl, nil
}

func (s *Store) sourceTlock(tlVictim tlock, slSource sdbl) ([]tlock, error) {
	condition, args := s.buildLikeCondition(tlVictim.Regions)

	query := `SELECT id, event_time, duration, p_process_name, os_thread, t_connectid, regions, locks, wait_connections, hash_context
        FROM tlock
        WHERE os_thread = ? AND t_connectid = ? AND p_process_name = ? AND event_time >= ? AND event_time <= ?
		` + condition + `
		ORDER BY event_time desc`

	allArgs := []any{
		slSource.OSThread, slSource.ConnectID, slSource.ProcessName, slSource.EventTime, tlVictim.EventTime - tlVictim.Duration,
	}

	allArgs = append(allArgs, args...)

	rows, err := s.db.Query(query, allArgs...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var tlocks []tlock
	for rows.Next() {
		var tl tlock
		err := rows.Scan(
			&tl.ID,
			&tl.EventTime,
			&tl.Duration,
			&tl.ProcessName,
			&tl.OSThread,
			&tl.ConnectID,
			&tl.Regions,
			&tl.Locks,
			&tl.WaitConnections,
			&tl.HashContext,
		)
		if err != nil {
			return nil, err
		}
		tlocks = append(tlocks, tl)
	}

	if err = rows.Err(); err != nil {
		return nil, err
	}
	return tlocks, nil
}

func (s *Store) buildLikeCondition(region string) (string, []any) {
	prefixes := strings.Split(region, ",")

	placeholders := make([]string, len(prefixes))
	args := make([]any, len(prefixes))
	for i, p := range prefixes {
		placeholders[i] = "regions LIKE ?"
		args[i] = "%" + p + "%"
	}

	condition := "AND (" + strings.Join(placeholders, " OR ") + ")"
	return condition, args
}

func (s *Store) openReadOnly() error {
	if s.dbPath == "" {
		return errors.New("database path is empty")
	}
	path, err := filepath.Abs(s.dbPath)
	if err != nil {
		return err
	}

	uriPath := filepath.ToSlash(path)
	if !strings.HasPrefix(uriPath, "/") {
		uriPath = "/" + uriPath
	}
	dsn := url.URL{Scheme: "file", Path: uriPath, RawQuery: "mode=ro"}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return fmt.Errorf("open %q: %w", path, err)
	}
	if err := db.Ping(); err != nil {
		return fmt.Errorf("open %q: %w", path, errors.Join(err, db.Close()))
	}

	s.db = db
	s.dbPath = path
	s.dbOpen = true
	return nil
}

func (s *Store) open() error {
	path, err := filepath.Abs(defaultAnalysisDBPath)
	if err != nil {
		return err
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return err
	}
	s.db = db
	s.dbPath = path
	s.dbOpen = true

	_, err = db.Exec("PRAGMA synchronous = OFF")
	if err != nil {
		return err
	}
	_, err = db.Exec("PRAGMA journal_mode = MEMORY")
	if err != nil {
		return err
	}
	_, err = db.Exec("PRAGMA cache_size = -1048576")
	if err != nil {
		return err
	}
	_, err = db.Exec("PRAGMA temp_store = MEMORY")
	if err != nil {
		return err
	}
	return nil
}

func (s *Store) closeStmt(stmt *sql.Stmt) {
	if stmt != nil {
		if err := stmt.Close(); err != nil {
			defLog.Errf("%v", err)
		}
	}
}

func (s *Store) openTran() error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	s.tx = tx

	queryContext := `INSERT INTO strings (hash, data) VALUES (?, ?)`
	stmtInsertContext, err := s.tx.Prepare(queryContext)
	if err != nil {
		return err
	}
	s.stmtInsertString = stmtInsertContext

	queryTtimeout := `INSERT INTO ttimeout (event_time, p_process_name, os_thread, t_connectid, wait_connections, hash_context) VALUES (?, ?, ?, ?, ?, ?)`
	stmtInserTtimeout, err := s.tx.Prepare(queryTtimeout)
	if err != nil {
		return err
	}
	s.stmtInsertTtimeout = stmtInserTtimeout

	queryTdeadlock := `INSERT INTO tdeadlock
		(event_time, p_process_name, os_thread, t_connectid, deadlock_connection_intersections, hash_context)
		VALUES (?, ?, ?, ?, ?, ?)`
	stmtInsertTdeadlock, err := s.tx.Prepare(queryTdeadlock)
	if err != nil {
		return err
	}
	s.stmtInsertTdeadlock = stmtInsertTdeadlock

	queryTlock := `INSERT INTO tlock (event_time, duration, p_process_name, os_thread, t_connectid, regions, locks, wait_connections, hash_context) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`
	stmtInsertTlock, err := s.tx.Prepare(queryTlock)
	if err != nil {
		return err
	}
	s.stmtInsertTlock = stmtInsertTlock

	querySdbl := `INSERT INTO sdbl (event_time, p_process_name, os_thread, t_connectid, func, hash_context) VALUES (?, ?, ?, ?, ?, ?)`
	stmtInsertSdbl, err := s.tx.Prepare(querySdbl)
	if err != nil {
		return err
	}
	s.stmtInsertSdbl = stmtInsertSdbl

	return nil
}

func (s *Store) commitTran() error {
	s.closeStmt(s.stmtInsertString)
	s.closeStmt(s.stmtInsertTtimeout)
	s.closeStmt(s.stmtInsertTdeadlock)
	s.closeStmt(s.stmtInsertTlock)
	s.closeStmt(s.stmtInsertSdbl)

	if err := s.tx.Commit(); err != nil {
		return err
	}

	return nil
}

func (s *Store) saveTtimeout(event *EventLog) error {
	hash, err := s.hashString(event.Value(CONTEXT))
	if err != nil {
		return err
	}
	osThread, err := strconv.ParseInt(event.Value(OS_THREAD), 10, 64)
	if err != nil {
		return err
	}
	tConnectId, err := strconv.ParseInt(event.Value(T_CONNECT_ID), 10, 64)
	if err != nil {
		return err
	}

	_, err = s.stmtInsertTtimeout.Exec(
		event.Time().UnixMicro(),
		event.Value(P_PROCESS_NAME),
		osThread,
		tConnectId,
		event.Value(WAIT_CONNECTION),
		int64(hash))
	return err
}

func (s *Store) saveTdeadlock(event *EventLog) error {
	osThread, err := strconv.ParseInt(event.Value(OS_THREAD), 10, 64)
	if err != nil {
		return err
	}
	tConnectID, err := strconv.ParseInt(event.Value(T_CONNECT_ID), 10, 64)
	if err != nil {
		return err
	}
	intersectionsHash, err := s.hashString(event.Value(DEADLOCK_CONNECTION_INTERSECTIONS))
	if err != nil {
		return err
	}
	contextHash, err := s.hashString(event.Value(CONTEXT))
	if err != nil {
		return err
	}

	_, err = s.stmtInsertTdeadlock.Exec(
		event.Time().UnixMicro(),
		event.Value(P_PROCESS_NAME),
		osThread,
		tConnectID,
		intersectionsHash,
		contextHash,
	)
	return err
}

func (s *Store) saveTlock(event *EventLog) error {
	hash, err := s.hashString(event.Value(CONTEXT))
	if err != nil {
		return err
	}
	osThread, err := strconv.ParseInt(event.Value(OS_THREAD), 10, 64)
	if err != nil {
		return err
	}
	tConnectId, err := strconv.ParseInt(event.Value(T_CONNECT_ID), 10, 64)
	if err != nil {
		return err
	}

	_, err = s.stmtInsertTlock.Exec(
		event.Time().UnixMicro(),
		event.Duration(),
		event.Value(P_PROCESS_NAME),
		osThread,
		tConnectId,
		TrimQuotedString(event.Value(REGIONS)),
		TrimQuotedString(event.Value(LOCKS)),
		event.Value(WAIT_CONNECTION),
		int64(hash))
	return err
}

func (s *Store) saveSsbl(event *EventLog) error {

	if event.Value(FUNC) != BEGIN_TRANSACTION {
		return nil
	}

	hash, err := s.hashString(event.Value(CONTEXT))
	if err != nil {
		return err
	}
	osThread, err := strconv.ParseInt(event.Value(OS_THREAD), 10, 64)
	if err != nil {
		return err
	}
	tConnectId, err := strconv.ParseInt(event.Value(T_CONNECT_ID), 10, 64)
	if err != nil {
		return err
	}

	_, err = s.stmtInsertSdbl.Exec(
		event.Time().UnixMicro(),
		event.Value(P_PROCESS_NAME),
		osThread,
		tConnectId,
		event.Value(FUNC),
		int64(hash))
	return err
}

func (s *Store) hashString(context string) (int64, error) {
	contextTrim := TrimQuotedString(context)
	data := unsafe.Slice(unsafe.StringData(contextTrim), len(contextTrim))
	hash := int64(crc64.Checksum(data, s.crc64Table))
	if _, ok := s.cache[hash]; !ok {
		if err := s.insertString(hash, contextTrim); err != nil {
			return 0, fmt.Errorf("error writing string to the database:%w", err)
		}
		s.cache[hash] = contextTrim
	}
	return hash, nil
}

func (s *Store) digest(hash int64) (string, error) {
	if data, ok := s.cache[hash]; !ok {
		str, err := s.selectString(hash)
		if err != nil {
			return data, err
		}
		s.cache[hash] = str
		return str, nil
	} else {
		return data, nil
	}
}

func (s *Store) insertString(hash int64, context string) error {
	_, err := s.stmtInsertString.Exec(hash, context)
	return err
}

func (s *Store) selectString(hash int64) (string, error) {
	var data string
	row := s.db.QueryRow(`SELECT data FROM strings WHERE hash = ?`, hash)

	err := row.Scan(
		&data,
	)
	if err != nil {
		return data, err
	}
	return data, nil
}

func (s *Store) initTables() error {
	query := `
    DROP TABLE IF EXISTS strings;
	DROP TABLE IF EXISTS ttimeout;
	DROP TABLE IF EXISTS tdeadlock;
	DROP TABLE IF EXISTS tlock;
	DROP TABLE IF EXISTS sdbl;
	CREATE TABLE IF NOT EXISTS strings (hash INTEGER PRIMARY KEY, data TEXT NOT NULL) WITHOUT ROWID;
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
	if err != nil {
		return err
	}

	return nil
}

func (s *Store) createIndexes() error {
	queries := []string{
		`CREATE INDEX IF NOT EXISTS idx_ttimeout ON ttimeout (t_connectid, os_thread, p_process_name, event_time);`,
		`CREATE INDEX IF NOT EXISTS idx_tlock ON tlock (t_connectid, os_thread, p_process_name, event_time);`,
		`CREATE INDEX IF NOT EXISTS idx_sdbl ON sdbl (t_connectid, p_process_name, func, event_time);`,
	}
	for _, q := range queries {
		if _, err := s.db.Exec(q); err != nil {
			return err
		}
	}
	return nil
}

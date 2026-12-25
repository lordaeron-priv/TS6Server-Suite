// Package store = SQLite-Persistenz fuer Events + RSVPs.
package store

import (
	"context"
	"database/sql"
	"fmt"

	_ "modernc.org/sqlite"
)

// Event = ein Kalender-Eintrag.
type Event struct {
	ID          int64
	Title       string
	Description string
	StartTS     int64 // unix
	DurationMin int
	ChannelName string // Name des Temp-Channels ("" = kein Temp-Raum)
	TempChannel bool
	ChannelCid  int64 // angelegte cid (0 = noch nicht erzeugt)
	CreatedBy   string
	CreatedTS   int64
	RemindMin   int
	Reminded    bool
	State       string // open|cancelled
}

// RSVP = eine Zusage/Absage.
type RSVP struct {
	EventID   int64
	Cldbid    string
	Name      string // Nickname-Snapshot fuer Anzeige
	State     string // yes|no|maybe
	Note      string
	UpdatedTS int64
}

// Store = DB-Handle.
type Store struct{ db *sql.DB }

// Open oeffnet/legt die SQLite-DB an + migriert das Schema.
func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // SQLite: serielle Schreibzugriffe
	if _, err := db.ExecContext(context.Background(), schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("schema: %w", err)
	}
	return &Store{db: db}, nil
}

func (s *Store) Close() error { return s.db.Close() }

// ---------- Events ----------

// CreateEvent legt ein Event an, liefert die ID.
func (s *Store) CreateEvent(e *Event) (int64, error) {
	r, err := s.db.Exec(`INSERT INTO events
		(title,description,start_ts,duration_min,channel_name,temp_channel,
		 created_by,created_ts,remind_min,state)
		VALUES (?,?,?,?,?,?,?,?,?,?)`,
		e.Title, e.Description, e.StartTS, e.DurationMin, e.ChannelName,
		b2i(e.TempChannel), e.CreatedBy, e.CreatedTS, e.RemindMin,
		"open")
	if err != nil {
		return 0, err
	}
	return r.LastInsertId()
}

// UpdateEvent schreibt die editierbaren Felder zurueck.
func (s *Store) UpdateEvent(e *Event) error {
	_, err := s.db.Exec(`UPDATE events SET
		title=?,description=?,start_ts=?,duration_min=?,channel_name=?,
		temp_channel=?,remind_min=?,state=? WHERE id=?`,
		e.Title, e.Description, e.StartTS, e.DurationMin, e.ChannelName,
		b2i(e.TempChannel), e.RemindMin, e.State, e.ID)
	return err
}

const evCols = `id,title,description,start_ts,duration_min,channel_name,
	temp_channel,channel_cid,created_by,created_ts,remind_min,reminded,state`

// GetEvent laedt ein Event.
func (s *Store) GetEvent(id int64) (*Event, error) {
	row := s.db.QueryRow(`SELECT `+evCols+` FROM events WHERE id=?`, id)
	return scanEvent(row)
}

// ListEvents liefert Events ab fromTS (default: kommende, state=open).
func (s *Store) ListEvents(fromTS int64, includeCancelled bool) ([]Event, error) {
	q := `SELECT ` + evCols + ` FROM events WHERE start_ts >= ?`
	args := []interface{}{fromTS}
	if !includeCancelled {
		q += ` AND state='open'`
	}
	q += ` ORDER BY start_ts`
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		e, err := scanEvent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *e)
	}
	return out, rows.Err()
}

// PendingReminders: offene Events, deren Reminder faellig ist.
func (s *Store) PendingReminders(nowTS int64) ([]Event, error) {
	rows, err := s.db.Query(`SELECT `+evCols+` FROM events
		WHERE state='open' AND reminded=0
		  AND start_ts - remind_min*60 <= ? AND start_ts > ?`, nowTS, nowTS)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		e, err := scanEvent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *e)
	}
	return out, rows.Err()
}

// DueTempChannels: Events deren Temp-Raum angelegt werden muss.
func (s *Store) DueTempChannels(nowTS, leadSec int64) ([]Event, error) {
	rows, err := s.db.Query(`SELECT `+evCols+` FROM events
		WHERE state='open' AND temp_channel=1 AND channel_cid=0
		  AND start_ts - ? <= ?`, leadSec, nowTS)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		e, err := scanEvent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *e)
	}
	return out, rows.Err()
}

// ExpiredTempChannels: Temp-Raeume, deren Event vorbei ist (Ende+grace).
func (s *Store) ExpiredTempChannels(nowTS, graceSec int64) ([]Event, error) {
	rows, err := s.db.Query(`SELECT `+evCols+` FROM events
		WHERE temp_channel=1 AND channel_cid>0
		  AND start_ts + duration_min*60 + ? <= ?`, graceSec, nowTS)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		e, err := scanEvent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *e)
	}
	return out, rows.Err()
}

// MarkReminded / SetChannelCid — kleine Setter.
func (s *Store) MarkReminded(id int64) error {
	_, err := s.db.Exec(`UPDATE events SET reminded=1 WHERE id=?`, id)
	return err
}

func (s *Store) SetChannelCid(id, cid int64) error {
	_, err := s.db.Exec(`UPDATE events SET channel_cid=? WHERE id=?`, cid, id)
	return err
}

func (s *Store) ClearChannelCid(id int64) error {
	_, err := s.db.Exec(`UPDATE events SET channel_cid=0 WHERE id=?`, id)
	return err
}

// ---------- RSVPs ----------

// SetRSVP legt/aktualisiert eine Anmeldung (Upsert).
func (s *Store) SetRSVP(r *RSVP) error {
	_, err := s.db.Exec(`INSERT INTO rsvps
		(event_id,cldbid,name,state,note,updated_ts) VALUES (?,?,?,?,?,?)
		ON CONFLICT(event_id,cldbid) DO UPDATE SET
		name=excluded.name,state=excluded.state,note=excluded.note,
		updated_ts=excluded.updated_ts`,
		r.EventID, r.Cldbid, r.Name, r.State, r.Note, r.UpdatedTS)
	return err
}

// ListRSVPs liefert alle Anmeldungen eines Events.
func (s *Store) ListRSVPs(eventID int64) ([]RSVP, error) {
	rows, err := s.db.Query(`SELECT event_id,cldbid,name,state,note,updated_ts
		FROM rsvps WHERE event_id=? ORDER BY state,updated_ts`, eventID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RSVP
	for rows.Next() {
		var r RSVP
		if err := rows.Scan(&r.EventID, &r.Cldbid, &r.Name, &r.State,
			&r.Note, &r.UpdatedTS); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ---------- scan ----------

type scanner interface {
	Scan(dest ...interface{}) error
}

func scanEvent(row scanner) (*Event, error) {
	var e Event
	var tc, rem int
	err := row.Scan(&e.ID, &e.Title, &e.Description, &e.StartTS,
		&e.DurationMin, &e.ChannelName, &tc, &e.ChannelCid,
		&e.CreatedBy, &e.CreatedTS, &e.RemindMin, &rem, &e.State)
	if err != nil {
		return nil, err
	}
	e.TempChannel = tc == 1
	e.Reminded = rem == 1
	return &e, nil
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

const schema = `
CREATE TABLE IF NOT EXISTS events (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  title TEXT NOT NULL,
  description TEXT NOT NULL DEFAULT '',
  start_ts INTEGER NOT NULL,
  duration_min INTEGER NOT NULL DEFAULT 60,
  channel_name TEXT NOT NULL DEFAULT '',
  temp_channel INTEGER NOT NULL DEFAULT 0,
  channel_cid INTEGER NOT NULL DEFAULT 0,
  created_by TEXT NOT NULL DEFAULT '',
  created_ts INTEGER NOT NULL,
  remind_min INTEGER NOT NULL DEFAULT 15,
  reminded INTEGER NOT NULL DEFAULT 0,
  state TEXT NOT NULL DEFAULT 'open'
);
CREATE TABLE IF NOT EXISTS rsvps (
  event_id INTEGER NOT NULL,
  cldbid TEXT NOT NULL,
  name TEXT NOT NULL DEFAULT '',
  state TEXT NOT NULL,
  note TEXT NOT NULL DEFAULT '',
  updated_ts INTEGER NOT NULL,
  PRIMARY KEY (event_id, cldbid)
);
CREATE INDEX IF NOT EXISTS idx_events_start ON events(start_ts);
`

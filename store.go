package main

import (
	"database/sql"
	"fmt"

	_ "github.com/mattn/go-sqlite3"
)

// Chat is one row of the chat or group list.
type Chat struct {
	JID     string
	Name    string
	IsGroup bool
	LastTS  int64
	Unread  int
}

// Msg is one stored message, already reduced to a single line of text.
type Msg struct {
	Chat      string // canonical chat JID (phone number for DMs, group JID for groups)
	ID        string
	Sender    string // canonical sender JID
	RawChat   string // chat JID as WhatsApp sent it (may be a LID), needed for read receipts
	RawSender string
	PushName  string
	FromMe    bool
	TS        int64
	Text      string
	Read      bool
}

type execer interface {
	Exec(query string, args ...any) (sql.Result, error)
}

// Store keeps chats and messages locally so the UI opens instantly and works offline.
type Store struct{ db *sql.DB }

const schema = `
CREATE TABLE IF NOT EXISTS chats (
	jid      TEXT PRIMARY KEY,
	name     TEXT NOT NULL DEFAULT '',
	is_group INTEGER NOT NULL DEFAULT 0,
	last_ts  INTEGER NOT NULL DEFAULT 0,
	unread   INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS messages (
	chat       TEXT NOT NULL,
	id         TEXT NOT NULL,
	sender     TEXT NOT NULL,
	raw_chat   TEXT NOT NULL,
	raw_sender TEXT NOT NULL,
	push_name  TEXT NOT NULL DEFAULT '',
	from_me    INTEGER NOT NULL,
	ts         INTEGER NOT NULL,
	text       TEXT NOT NULL,
	read       INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (chat, id)
);
CREATE INDEX IF NOT EXISTS messages_chat_ts ON messages (chat, ts);
`

func OpenStore(path string) (*Store, error) {
	db, err := sql.Open("sqlite3", "file:"+path+"?_journal_mode=WAL&_synchronous=NORMAL&_busy_timeout=5000")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		return nil, fmt.Errorf("creating schema: %w", err)
	}
	return &Store{db: db}, nil
}

func (s *Store) Close() error { return s.db.Close() }

// Tx runs fn inside one transaction; history sync writes thousands of rows at once.
func (s *Store) Tx(fn func(q execer) error) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// upsertChat creates the chat or updates it. An empty name keeps the stored one,
// last_ts only moves forward and unreadDelta is added to the counter.
func upsertChat(q execer, jid string, isGroup bool, name string, ts int64, unreadDelta int) error {
	_, err := q.Exec(`
		INSERT INTO chats (jid, name, is_group, last_ts, unread) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (jid) DO UPDATE SET
			name     = CASE WHEN excluded.name != '' THEN excluded.name ELSE chats.name END,
			is_group = excluded.is_group,
			last_ts  = MAX(chats.last_ts, excluded.last_ts),
			unread   = chats.unread + excluded.unread`,
		jid, name, isGroup, ts, unreadDelta)
	return err
}

// insertMsg stores a message once; it reports whether the row is new.
func insertMsg(q execer, m Msg) (bool, error) {
	res, err := q.Exec(`
		INSERT OR IGNORE INTO messages (chat, id, sender, raw_chat, raw_sender, push_name, from_me, ts, text, read)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		m.Chat, m.ID, m.Sender, m.RawChat, m.RawSender, m.PushName, m.FromMe, m.TS, m.Text, m.Read)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (s *Store) UpsertChat(jid string, isGroup bool, name string, ts int64, unreadDelta int) error {
	return upsertChat(s.db, jid, isGroup, name, ts, unreadDelta)
}

func (s *Store) InsertMsg(m Msg) (bool, error) { return insertMsg(s.db, m) }

func updateText(q execer, chat, id, text string) error {
	_, err := q.Exec(`UPDATE messages SET text = ? WHERE chat = ? AND id = ?`, text, chat, id)
	return err
}

func (s *Store) Chats() ([]Chat, error) {
	rows, err := s.db.Query(`SELECT jid, name, is_group, last_ts, unread FROM chats ORDER BY last_ts DESC, name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Chat
	for rows.Next() {
		var c Chat
		if err := rows.Scan(&c.JID, &c.Name, &c.IsGroup, &c.LastTS, &c.Unread); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Store) Chat(jid string) (Chat, bool) {
	var c Chat
	err := s.db.QueryRow(`SELECT jid, name, is_group, last_ts, unread FROM chats WHERE jid = ?`, jid).
		Scan(&c.JID, &c.Name, &c.IsGroup, &c.LastTS, &c.Unread)
	return c, err == nil
}

// Messages returns the newest `limit` messages of a chat, oldest first.
func (s *Store) Messages(chat string, limit int) ([]Msg, error) {
	rows, err := s.db.Query(`
		SELECT chat, id, sender, raw_chat, raw_sender, push_name, from_me, ts, text, read FROM (
			SELECT *, rowid AS rid FROM messages WHERE chat = ? ORDER BY ts DESC, rowid DESC LIMIT ?
		) ORDER BY ts, rid`, chat, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanMsgs(rows)
}

func (s *Store) UnreadIncoming(chat string) ([]Msg, error) {
	rows, err := s.db.Query(`
		SELECT chat, id, sender, raw_chat, raw_sender, push_name, from_me, ts, text, read
		FROM messages WHERE chat = ? AND from_me = 0 AND read = 0 ORDER BY ts`, chat)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanMsgs(rows)
}

func (s *Store) MarkReadLocal(chat string) error {
	if _, err := s.db.Exec(`UPDATE messages SET read = 1 WHERE chat = ? AND read = 0`, chat); err != nil {
		return err
	}
	_, err := s.db.Exec(`UPDATE chats SET unread = 0 WHERE jid = ?`, chat)
	return err
}

func scanMsgs(rows *sql.Rows) ([]Msg, error) {
	var out []Msg
	for rows.Next() {
		var m Msg
		if err := rows.Scan(&m.Chat, &m.ID, &m.Sender, &m.RawChat, &m.RawSender, &m.PushName,
			&m.FromMe, &m.TS, &m.Text, &m.Read); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

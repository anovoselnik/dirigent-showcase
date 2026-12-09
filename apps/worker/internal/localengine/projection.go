package localengine

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"
)

// SQLite is disposable display/recovery state, never lease or effect authority.
type projection struct{ db *sql.DB }

func openProjection(root string) (*projection, Snapshot, error) {
	path := filepath.Join(root, "state/worker.db")
	var snapshot Snapshot
	if err := privateDirectory(filepath.Dir(path)); err != nil {
		return nil, snapshot, err
	}
	for _, suffix := range []string{"", "-journal", "-wal", "-shm"} {
		if err := safeFile(path + suffix); err != nil {
			return nil, snapshot, err
		}
	}
	f, err := privateFile(path, os.O_CREATE|os.O_RDWR)
	if err != nil {
		return nil, snapshot, err
	}
	f.Close()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, snapshot, err
	}
	db.SetMaxOpenConns(1)
	var version int
	queryErr := db.QueryRow("PRAGMA user_version").Scan(&version)
	var check string
	if queryErr == nil {
		queryErr = db.QueryRow("PRAGMA quick_check").Scan(&check)
	}
	if queryErr == nil && version == 1 {
		var data []byte
		queryErr = db.QueryRow("SELECT snapshot FROM projection WHERE id=1").Scan(&data)
		if errors.Is(queryErr, sql.ErrNoRows) {
			queryErr = nil
		} else if queryErr == nil {
			queryErr = json.Unmarshal(data, &snapshot)
		}
	}
	if queryErr != nil || check != "ok" || version != 1 {
		snapshot = Snapshot{}
		// Close before preserving every SQLite sidecar. Never touch workspaces or logs.
		db.Close()
		stamp := fmt.Sprintf(".backup-%d", time.Now().UnixNano())
		for _, suffix := range []string{"", "-journal", "-wal", "-shm"} {
			if err := os.Rename(path+suffix, path+stamp+suffix); err != nil && !os.IsNotExist(err) {
				return nil, snapshot, err
			}
		}
		f, err := privateFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR)
		if err != nil {
			return nil, snapshot, err
		}
		f.Close()
		db, err = sql.Open("sqlite", path)
		if err != nil {
			return nil, snapshot, err
		}
		db.SetMaxOpenConns(1)
	}
	if _, err := db.Exec(`PRAGMA journal_mode=DELETE; PRAGMA synchronous=FULL;
 CREATE TABLE IF NOT EXISTS projection (id INTEGER PRIMARY KEY CHECK(id=1), snapshot TEXT NOT NULL);
 PRAGMA user_version=1;`); err != nil {
		db.Close()
		return nil, snapshot, err
	}
	if snapshot.Tasks == nil {
		snapshot.Tasks = map[string]TaskState{}
	}
	return &projection{db}, snapshot, nil
}
func (p *projection) save(snapshot Snapshot) error {
	data, err := json.Marshal(snapshot)
	if err != nil {
		return err
	}
	_, err = p.db.Exec("INSERT INTO projection(id,snapshot) VALUES(1,?) ON CONFLICT(id) DO UPDATE SET snapshot=excluded.snapshot", string(data))
	return err
}

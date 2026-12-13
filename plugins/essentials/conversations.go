package essentials

import (
	"database/sql"
	"time"
)

// A sequence is unique only within one account and conversation.
type MessageRef struct {
	Self  int64
	Scene string
	Peer  int64
	Seq   int64
}

func InitConversations() error {
	db, err := database()
	if err != nil {
		return err
	}
	_, err = db.Exec(`CREATE TABLE IF NOT EXISTS ai_forwards (
 self INTEGER NOT NULL, scene TEXT NOT NULL, peer INTEGER NOT NULL, seq INTEGER NOT NULL,
 created INTEGER NOT NULL, content BLOB NOT NULL,
 PRIMARY KEY(self,scene,peer,seq))`)
	return err
}

func SaveConversation(ref MessageRef, content []byte) error {
	db, err := database()
	if err != nil {
		return err
	}
	_, err = db.Exec(`INSERT OR REPLACE INTO ai_forwards(self,scene,peer,seq,created,content) VALUES(?,?,?,?,?,?)`,
		ref.Self, ref.Scene, ref.Peer, ref.Seq, time.Now().Unix(), content)
	return err
}

func LoadConversation(ref MessageRef, ttl time.Duration) ([]byte, error) {
	db, err := database()
	if err != nil {
		return nil, err
	}
	var content []byte
	err = db.QueryRow(`SELECT content FROM ai_forwards WHERE self=? AND scene=? AND peer=? AND seq=? AND created>?`,
		ref.Self, ref.Scene, ref.Peer, ref.Seq, time.Now().Add(-ttl).Unix()).Scan(&content)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return content, err
}

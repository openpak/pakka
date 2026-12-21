package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

func (s *Store) ChatCreate(id, account string, doc any, max int) (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, account); err != nil {
		return false, err
	}
	tag, err := tx.Exec(ctx, `INSERT INTO pakka_chat_conversations(id,account,doc)
 SELECT $1,$2,$3::jsonb WHERE (SELECT count(*) FROM pakka_chat_conversations WHERE account=$2)<$4`, id, account, doc, max)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, tx.Commit(ctx)
}

func (s *Store) ChatList(account string, dst any) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return s.db.QueryRow(ctx, `SELECT coalesce(jsonb_agg(doc-'messages' ORDER BY updated_at DESC),'[]') FROM pakka_chat_conversations WHERE account=$1`, account).Scan(dst)
}

// ChatRead uses one snapshot for metadata and messages. A negative limit reads
// the whole transcript, zero checks ownership, positive limits bound model input.
func (s *Store) ChatRead(account, id string, limit int, dst any) (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	err := s.db.QueryRow(ctx, `SELECT (c.doc-'messages') || jsonb_build_object('messages',
 CASE WHEN $3::int=0 THEN '[]'::jsonb
 WHEN jsonb_array_length(c.doc->'messages')>0 THEN c.doc->'messages'
 ELSE (SELECT coalesce(jsonb_agg(m.doc ORDER BY m.seq),'[]') FROM
 (SELECT seq,doc FROM pakka_chat_messages WHERE conversation=c.id ORDER BY seq DESC LIMIT nullif($3,-1)) m) END)
 FROM pakka_chat_conversations c WHERE account=$1 AND id=$2`, account, id, limit).Scan(dst)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// ChatAppend migrates a legacy inline transcript exactly once under a row lock.
func (s *Store) ChatAppend(account, id, title string, msg any) (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	var legacy bool
	err = tx.QueryRow(ctx, `SELECT coalesce(jsonb_array_length(doc->'messages'),0)>0 FROM pakka_chat_conversations WHERE account=$1 AND id=$2 FOR UPDATE`, account, id).Scan(&legacy)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if legacy {
		_, err = tx.Exec(ctx, `INSERT INTO pakka_chat_messages(conversation,doc)
 SELECT id,m.value FROM pakka_chat_conversations c CROSS JOIN LATERAL jsonb_array_elements(c.doc->'messages') WITH ORDINALITY m WHERE id=$1 ORDER BY m.ordinality`, id)
		if err != nil {
			return false, err
		}
	}
	_, err = tx.Exec(ctx, `WITH added AS (INSERT INTO pakka_chat_messages(conversation,doc) VALUES($1,$2) RETURNING doc)
 UPDATE pakka_chat_conversations c SET updated_at=now(),doc=(c.doc-'messages') ||
 jsonb_build_object('updated',added.doc->'at','title',coalesce(nullif(c.doc->>'title',''),$3::text))
 FROM added WHERE c.id=$1`, id, msg, title)
	if err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}

func (s *Store) ChatRemove(account, id string) (int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	tag, err := s.db.Exec(ctx, `DELETE FROM pakka_chat_conversations WHERE account=$1 AND ($2='' OR id=$2)`, account, id)
	return int(tag.RowsAffected()), err
}

func (s *Store) ChatPurge(cut time.Time) (int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	tag, err := s.db.Exec(ctx, `DELETE FROM pakka_chat_conversations WHERE (doc->>'updated')::timestamptz < $1`, cut)
	return int(tag.RowsAffected()), err
}

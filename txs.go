package main

import (
	"net/http"
	"os"
	"strconv"
	"strings"
)

// Kinds a client may create directly. netting and revert txs are made by
// their own endpoints; the UI only sends payment (splits are expense).
var kindOK = map[string]bool{"expense": true, "payment": true, "adjust": true}

// readNote reads the memo and link fields of a record form. label names the
// memo in errors ("メモ" / "理由"); required makes an empty memo an error.
func readNote(r *http.Request, label string, required bool) (memo, link, msg string) {
	memo = strings.TrimSpace(r.FormValue("memo"))
	link = strings.TrimSpace(r.FormValue("link"))
	switch {
	case required && memo == "":
		return "", "", label + "を入力してください"
	case len([]rune(memo)) > 500:
		return "", "", label + "は500文字以内にしてください"
	}
	if msg := checkLink(link); msg != "" {
		return "", "", msg
	}
	return memo, link, ""
}

func parseAmount(s string) (int64, bool) {
	n, _ := strconv.ParseInt(s, 10, 64)
	return n, n > 0 && n <= maxAmount
}

// handleCreateTx records one tx with a peer (multipart, so evidence photos
// can ride along): kind, peer, creditor (me|peer), amount, memo, link, images.
func (s *server) handleCreateTx(w http.ResponseWriter, r *http.Request, me User) {
	if !parseUpload(w, r) {
		return
	}
	defer r.MultipartForm.RemoveAll()
	kind := r.FormValue("kind")
	if !kindOK[kind] {
		fail(w, 400, "種類が正しくありません")
		return
	}
	peerEmail, ok := normEmail(r.FormValue("peer"))
	if !ok {
		fail(w, 400, "相手のメールアドレスを正しく入力してください")
		return
	}
	if peerEmail == me.Email {
		fail(w, 400, "自分自身とは記録できません")
		return
	}
	amount, ok := parseAmount(r.FormValue("amount"))
	if !ok {
		fail(w, 400, "金額は1〜1億円で入力してください")
		return
	}
	creditor := r.FormValue("creditor")
	if creditor != "me" && creditor != "peer" {
		fail(w, 400, "方向を選んでください")
		return
	}
	memo, link, msg := readNote(r, "メモ", false)
	if msg == "" && kind == "expense" && memo == "" {
		msg = "内容を入力してください"
	}
	if msg != "" {
		fail(w, 400, msg)
		return
	}
	imgs, msg := readImages(r)
	if msg != "" {
		fail(w, 400, msg)
		return
	}
	peer, err := userByEmail(s.db, peerEmail)
	if err != nil {
		fail(w, 500, "保存に失敗しました")
		return
	}
	t := newTx{ID: newID(8), Kind: kind, Creditor: peer.ID, Debtor: me.ID, Proposer: me.ID, Amount: amount, Memo: memo, Link: link}
	if creditor == "me" {
		t.Creditor, t.Debtor = me.ID, peer.ID
	}
	if t.Images, err = saveImages(s.uploadDir(t.ID), imgs); err != nil {
		fail(w, 500, "保存に失敗しました")
		return
	}
	if err := insertTx(s.db, t); err != nil {
		fail(w, 500, "保存に失敗しました")
		return
	}
	s.respondTx(w, t.ID, me)
}

// respondTx answers 201 with the stored tx as me sees it.
func (s *server) respondTx(w http.ResponseWriter, id string, me User) {
	t, err := txByID(s.db, id)
	if err != nil {
		fail(w, 500, "読み込みに失敗しました")
		return
	}
	writeJSON(w, 201, viewTx(*t, me.ID))
}

// myTx loads a tx I'm a party to; anyone else gets "not found".
func myTx(q querier, id string, me User) (*Tx, bool) {
	t, err := txByID(q, id)
	if err != nil || (t.Creditor.ID != me.ID && t.Debtor.ID != me.ID) {
		return nil, false
	}
	return t, true
}

// handleCancel: whoever recorded a tx can take it back (no approval step).
func (s *server) handleCancel(w http.ResponseWriter, r *http.Request, me User) {
	t, ok := myTx(s.db, r.PathValue("id"), me)
	switch {
	case !ok:
		fail(w, 404, "記録が見つかりません")
		return
	case t.Proposer.ID != me.ID:
		fail(w, 403, "取り消せるのは記録した本人だけです")
		return
	case t.Kind == "netting":
		fail(w, 400, "相殺の記録は取り消せません")
		return
	case t.RevertedBy != "":
		fail(w, 400, "指摘されている記録は取り消せません")
		return
	}
	res, err := s.db.Exec(`UPDATE txs SET status = 'cancelled', decided_at = ? WHERE id = ? AND status IN ('accepted', 'pending')`, now(), t.ID)
	if n, _ := res.RowsAffected(); err != nil || n == 0 {
		fail(w, 409, "すでに取り消されています")
		return
	}
	t.Status = "cancelled"
	writeJSON(w, 200, viewTx(*t, me.ID))
}

// handleRevert (指摘) undoes the other party's record with a reverse tx.
// The revert is an ordinary tx (memo, link, photos) with creditor and debtor
// swapped, so it cancels the original in the balance. Reverting a revert
// re-creates the original effect.
func (s *server) handleRevert(w http.ResponseWriter, r *http.Request, me User) {
	if !parseUpload(w, r) {
		return
	}
	defer r.MultipartForm.RemoveAll()
	memo, link, msg := readNote(r, "理由", true)
	if msg != "" {
		fail(w, 400, msg)
		return
	}
	imgs, msg := readImages(r)
	if msg != "" {
		fail(w, 400, msg)
		return
	}
	dbtx, err := s.db.Begin()
	if err != nil {
		fail(w, 500, "保存に失敗しました")
		return
	}
	defer dbtx.Rollback()
	t, ok := myTx(dbtx, r.PathValue("id"), me)
	switch {
	case !ok:
		fail(w, 404, "記録が見つかりません")
		return
	case t.Status != "accepted":
		fail(w, 400, "この記録は残高に入っていません")
		return
	case t.Proposer.ID == me.ID:
		fail(w, 400, "自分の記録は「取り消す」を使ってください")
		return
	case t.Kind == "netting":
		fail(w, 400, "相殺の記録には指摘できません")
		return
	case t.RevertedBy != "":
		fail(w, 409, "この記録はすでに指摘されています")
		return
	}
	rv := newTx{ID: newID(8), Kind: "revert", Creditor: t.Debtor.ID, Debtor: t.Creditor.ID, Proposer: me.ID,
		Amount: t.Amount, Memo: memo, Link: link, Reverts: t.ID}
	if rv.Images, err = saveImages(s.uploadDir(rv.ID), imgs); err == nil {
		err = insertTx(dbtx, rv)
	}
	if err != nil || dbtx.Commit() != nil {
		os.RemoveAll(s.uploadDir(rv.ID))
		fail(w, 500, "保存に失敗しました")
		return
	}
	s.respondTx(w, rv.ID, me)
}

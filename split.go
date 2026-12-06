package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"sort"
	"strconv"
)

const maxWeight = 99

// splitShares divides total among the other members by weight and returns
// what each of them owes the payer. myWeight is the payer's own weight
// (0 = the payer isn't part of the split).
//
// Shares are rounded down. When the payer is included, the payer absorbs the
// leftover yen; otherwise the leftover goes one yen at a time to the members
// with the largest fractional parts (earlier members win ties), so the shares
// add up to exactly total.
func splitShares(total, myWeight int64, weights []int64) []int64 {
	sum := myWeight
	for _, w := range weights {
		sum += w
	}
	shares := make([]int64, len(weights))
	rems := make([]int64, len(weights))
	var given int64
	for i, w := range weights {
		shares[i] = total * w / sum
		rems[i] = total * w % sum
		given += shares[i]
	}
	if myWeight > 0 {
		return shares
	}
	order := make([]int, len(weights))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(a, b int) bool { return rems[order[a]] > rems[order[b]] })
	for k := 0; given < total; k++ {
		shares[order[k%len(order)]]++
		given++
	}
	return shares
}

func yenStr(n int64) string {
	s := strconv.FormatInt(n, 10)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return "¥" + s
}

// handleSplit: I paid total and divide it among people by weight, one tx per
// other person. Multipart: total, memo, link, images, myWeight (0 = I'm not
// part of it), members = JSON [{email, weight}].
func (s *server) handleSplit(w http.ResponseWriter, r *http.Request, me User) {
	if !parseUpload(w, r) {
		return
	}
	defer r.MultipartForm.RemoveAll()
	memo, link, msg := readNote(r, "メモ", false)
	if msg != "" {
		fail(w, 400, msg)
		return
	}
	total, ok := parseAmount(r.FormValue("total"))
	if !ok {
		fail(w, 400, "金額は1〜1億円で入力してください")
		return
	}
	myWeight, err := strconv.ParseInt(r.FormValue("myWeight"), 10, 64)
	if err != nil || myWeight < 0 || myWeight > maxWeight {
		fail(w, 400, "割合は1〜99で入力してください")
		return
	}
	var reqMembers []struct {
		Email  string `json:"email"`
		Weight int64  `json:"weight"`
	}
	if json.Unmarshal([]byte(r.FormValue("members")), &reqMembers) != nil {
		fail(w, 400, "不正なリクエストです")
		return
	}
	seen := map[string]bool{}
	var emails []string
	weights := []int64{}
	for _, m := range reqMembers {
		e, ok := normEmail(m.Email)
		if !ok {
			fail(w, 400, "メールアドレスの形式が正しくありません: "+m.Email)
			return
		}
		if e == me.Email || seen[e] {
			fail(w, 400, "同じ人が重複しています")
			return
		}
		if m.Weight < 1 || m.Weight > maxWeight {
			fail(w, 400, "割合は1〜99で入力してください")
			return
		}
		seen[e] = true
		emails = append(emails, e)
		weights = append(weights, m.Weight)
	}
	if len(emails) == 0 || len(emails) > 30 {
		fail(w, 400, "相手を1〜30人選んでください")
		return
	}
	shares := splitShares(total, myWeight, weights)
	for _, sh := range shares {
		if sh <= 0 {
			fail(w, 400, "金額が少なすぎて割り切れません")
			return
		}
	}
	imgs, msg := readImages(r)
	if msg != "" {
		fail(w, 400, msg)
		return
	}
	people := len(emails)
	if myWeight > 0 {
		people++
	}
	note := fmt.Sprintf("割り勘・総額 %s・%d人", yenStr(total), people)
	if memo == "" {
		memo = note
	} else {
		memo += "（" + note + "）"
	}

	sid := newID(8)
	var saved []string // tx ids with files on disk, removed if we fail
	committed := false
	defer func() {
		if !committed {
			for _, id := range saved {
				os.RemoveAll(s.uploadDir(id))
			}
		}
	}()
	dbtx, err := s.db.Begin()
	if err != nil {
		fail(w, 500, "保存に失敗しました")
		return
	}
	defer dbtx.Rollback()
	for i, e := range emails {
		peer, err := userByEmail(dbtx, e)
		if err != nil {
			fail(w, 500, "保存に失敗しました")
			return
		}
		t := newTx{ID: newID(8), Kind: "expense", Creditor: me.ID, Debtor: peer.ID, Proposer: me.ID,
			Amount: shares[i], Memo: memo, Link: link, SplitID: sid}
		// each tx keeps its own copy of the photos, so access stays per pair
		t.Images, err = saveImages(s.uploadDir(t.ID), imgs)
		if len(t.Images) > 0 {
			saved = append(saved, t.ID)
		}
		if err == nil {
			err = insertTx(dbtx, t)
		}
		if err != nil {
			fail(w, 500, "保存に失敗しました")
			return
		}
	}
	if dbtx.Commit() != nil {
		fail(w, 500, "保存に失敗しました")
		return
	}
	committed = true
	writeJSON(w, 201, map[string]any{"splitId": sid, "shares": shares, "count": len(emails)})
}

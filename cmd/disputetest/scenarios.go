package main

import (
	"bytes"
	"fmt"
	"strings"
)

var (
	pngHead = []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x06\x00\x00\x00\x1f\x15\xc4\x89")
	mp4Head = []byte("\x00\x00\x00\x18ftypmp42\x00\x00\x00\x00mp42isom")
)

func pad(head []byte, size int) []byte {
	return append(append([]byte{}, head...), bytes.Repeat([]byte{0}, size-len(head))...)
}

func (s *suite) tok(n string) string { return s.u[n].token }

func (s *suite) post(disputeID, who, text string) (int, map[string]any) {
	st, resp, _ := s.api.Multipart("/api/v1/disputes/"+disputeID+"/comments", s.tok(who), map[string]string{"text": text}, "", nil)
	return st, resp
}

func (s *suite) listContract(who, query string) map[string]any {
	st, resp, err := s.api.JSON("GET", "/api/contracts/list?"+query, s.tok(who), nil)
	if err != nil || st != 200 {
		return nil
	}
	rows, _ := resp["data"].([]any)
	if len(rows) == 0 {
		return nil
	}
	row, _ := rows[0].(map[string]any)
	return row
}

func comments(row map[string]any) []any {
	l, _ := dig(row, "dispute", "comments").([]any)
	return l
}

func ids(list []any) []string {
	out := []string{}
	for _, c := range list {
		m, _ := c.(map[string]any)
		out = append(out, str(m, "id"))
	}
	return out
}

func eq(a []string, b ...string) bool { return strings.Join(a, ",") == strings.Join(b, ",") }

func (s *suite) scenarios() {
	s.r.Section("Setup")
	s.r.MustCheck("register client, freelancer and an outsider", func() (string, error) {
		for _, n := range []string{"client", "freelancer", "outsider"} {
			if err := s.register(n); err != nil {
				return "", fmt.Errorf("%s: %w", n, err)
			}
		}
		return "3 users", nil
	})
	s.r.MustCheck("a category exists", func() (string, error) {
		var id string
		if err := s.g.Raw(`SELECT id FROM categories WHERE deleted_at IS NULL LIMIT 1`).Scan(&id).Error; err != nil || id == "" {
			return "", fmt.Errorf("no category: %v", err)
		}
		s.cat = id
		return id, nil
	})

	var contractID, proposalID, activeContract, activeProposal, disputeID string
	s.r.MustCheck("a contract exists and the client files a dispute through the API", func() (string, error) {
		var err error
		if contractID, proposalID, err = s.contract("disputed", "active"); err != nil {
			return "", err
		}
		st, resp, err := s.api.Form("/api/v1/disputes", s.tok("client"), map[string][]string{
			"contract_id": {contractID}, "reason": {"Work not done"}, "description": {"The freelancer never showed up."},
		})
		if err != nil || st != 201 {
			return "", fmt.Errorf("status %d: %s %v", st, errMsg(resp), err)
		}
		disputeID = str(resp, "data", "id")
		return disputeID, nil
	})
	s.r.MustCheck("a second, undisputed contract exists", func() (string, error) {
		var err error
		activeContract, activeProposal, err = s.contract("active", "active")
		return activeContract, err
	})

	s.r.Section("contracts/list returns the dispute")
	for _, q := range []string{"contract_id=%s", "proposal_id=%s"} {
		q := q
		s.r.Check("by "+strings.Split(q, "=")[0]+": dispute_id and an empty comments list (not null)", func() (string, error) {
			key := contractID
			if strings.HasPrefix(q, "proposal") {
				key = proposalID
			}
			row := s.listContract("client", fmt.Sprintf(q, key))
			if row == nil {
				return "", fmt.Errorf("contract not returned")
			}
			if str(row, "status") != "disputed" || str(row, "dispute_id") != disputeID || str(row, "dispute", "id") != disputeID {
				return "", fmt.Errorf("status=%s dispute_id=%s dispute.id=%s want %s", str(row, "status"), str(row, "dispute_id"), str(row, "dispute", "id"), disputeID)
			}
			if _, ok := dig(row, "dispute", "comments").([]any); !ok {
				return "", fmt.Errorf("comments is %v, want []", dig(row, "dispute", "comments"))
			}
			return disputeID, nil
		})
	}
	s.r.Check("the other party sees the same dispute id", func() (string, error) {
		row := s.listContract("freelancer", "contract_id="+contractID)
		return str(row, "dispute_id"), nilIf(row != nil && str(row, "dispute_id") == disputeID, "different or missing")
	})
	s.r.Check("an undisputed contract has no dispute_id or dispute", func() (string, error) {
		row := s.listContract("client", "proposal_id="+activeProposal)
		if row == nil {
			return "", fmt.Errorf("not returned")
		}
		if _, has := row["dispute_id"]; has {
			return "", fmt.Errorf("dispute_id present")
		}
		if _, has := row["dispute"]; has {
			return "", fmt.Errorf("dispute present")
		}
		return "absent", nil
	})
	s.r.Check("an outsider can't see the contract, so can't see its dispute", func() (string, error) {
		return "hidden", nilIf(s.listContract("outsider", "contract_id="+contractID) == nil, "outsider got the contract")
	})

	s.r.Section("Adding text comments")
	var c1, c2, c3 string
	s.r.Check("the client adds a comment (201)", func() (string, error) {
		st, resp := s.post(disputeID, "client", "  Here is what happened.  ")
		if st != 201 {
			return "", fmt.Errorf("status %d: %s", st, errMsg(resp))
		}
		c1 = str(resp, "data", "id")
		d := resp["data"].(map[string]any)
		if d["type"] != "text" || d["role"] != "client" || d["text"] != "Here is what happened." || str(d, "user", "id") != s.u["client"].id || str(d, "user", "first_name") != "Client" {
			return "", fmt.Errorf("data %v", d)
		}
		if _, leaks := dig(d, "user", "email").(string); leaks {
			return "", fmt.Errorf("author email exposed")
		}
		return c1, nil
	})
	s.r.Check("the freelancer replies via a JSON body (201)", func() (string, error) {
		st, resp, _ := s.api.JSON("POST", "/api/v1/disputes/"+disputeID+"/comments", s.tok("freelancer"), map[string]any{"text": "I was there at 9am."})
		if st != 201 {
			return "", fmt.Errorf("status %d: %s", st, errMsg(resp))
		}
		c2 = str(resp, "data", "id")
		return c2, nilIf(str(resp, "data", "role") == "freelancer", "role should be freelancer")
	})
	s.r.Check("a third comment (unicode, exactly 2000 characters) is accepted", func() (string, error) {
		st, resp := s.post(disputeID, "client", strings.Repeat("é", 2000))
		c3 = str(resp, "data", "id")
		return fmt.Sprint(st), want(st, 201)
	})
	s.r.Check("contracts/list shows all comments, oldest first, to both parties", func() (string, error) {
		for _, who := range []string{"client", "freelancer"} {
			got := ids(comments(s.listContract(who, "contract_id="+contractID)))
			if !eq(got, c1, c2, c3) {
				return "", fmt.Errorf("%s sees %v, want [%s %s %s]", who, got, c1, c2, c3)
			}
		}
		return "3 comments", nil
	})
	s.r.Check("GET /disputes/:id returns the same comments", func() (string, error) {
		st, resp, _ := s.api.JSON("GET", "/api/v1/disputes/"+disputeID, s.tok("freelancer"), nil)
		l, _ := dig(resp, "data", "comments").([]any)
		return fmt.Sprint(st), nilIf(st == 200 && eq(ids(l), c1, c2, c3), fmt.Sprintf("status %d comments %v", st, ids(l)))
	})
	s.r.Check("GET /disputes (my disputes) carries comments too", func() (string, error) {
		_, resp, _ := s.api.JSON("GET", "/api/v1/disputes?limit=5", s.tok("client"), nil)
		rows, _ := resp["data"].([]any)
		for _, r := range rows {
			m := r.(map[string]any)
			if str(m, "id") == disputeID {
				l, _ := m["comments"].([]any)
				return fmt.Sprint(len(l)), nilIf(len(l) == 3, "wrong count")
			}
		}
		return "", fmt.Errorf("dispute not in list")
	})

	s.r.Check("a plain form-encoded comment works too (201)", func() (string, error) {
		st, resp, _ := s.api.Form("/api/v1/disputes/"+disputeID+"/comments", s.tok("client"), map[string][]string{"text": {"form encoded"}})
		if st == 201 {
			// keep the ordering checks below simple
			s.api.JSON("DELETE", "/api/v1/disputes/"+disputeID+"/comments/"+str(resp, "data", "id"), s.tok("client"), nil)
		}
		return fmt.Sprint(st), want(st, 201)
	})

	s.r.Section("Rejected comments")
	for _, c := range []struct {
		name, who, text string
		want            int
	}{
		{"empty text", "client", "", 400},
		{"whitespace only", "client", "   \n\t ", 400},
		{"2001 characters", "client", strings.Repeat("a", 2001), 400},
		{"an outsider", "outsider", "let me in", 403},
	} {
		c := c
		s.r.Check(c.name+fmt.Sprintf(" is refused (%d)", c.want), func() (string, error) {
			st, resp := s.post(disputeID, c.who, c.text)
			return errMsg(resp), want(st, c.want)
		})
	}
	s.r.Check("an unknown dispute is 404", func() (string, error) {
		st, _ := s.post("00000000-0000-0000-0000-000000000000", "client", "hi")
		return fmt.Sprint(st), want(st, 404)
	})
	s.r.Check("no login is 401", func() (string, error) {
		st, _, _ := s.api.JSON("POST", "/api/v1/disputes/"+disputeID+"/comments", "", map[string]any{"text": "hi"})
		return fmt.Sprint(st), want(st, 401)
	})
	s.r.Check("a refused comment adds nothing", func() (string, error) {
		n := len(comments(s.listContract("client", "contract_id="+contractID)))
		return fmt.Sprint(n), nilIf(n == 3, fmt.Sprintf("%d comments, want 3", n))
	})

	s.r.Section("Image and video comments")
	file := func(name string, body []byte) (int, map[string]any) {
		st, resp, _ := s.api.Multipart("/api/v1/disputes/"+disputeID+"/comments", s.tok("client"), map[string]string{"text": "caption"}, name, body)
		return st, resp
	}
	count := func() int { return len(comments(s.listContract("client", "contract_id="+contractID))) }
	before := count()
	for _, c := range []struct {
		name, file string
		body       []byte
		want       int
	}{
		{"a text file named .png", "evil.png", []byte("just text, not an image at all"), 415},
		{"an HTML file", "page.html", []byte("<html><script>alert(1)</script></html>"), 415},
		{"an executable", "run.exe", append([]byte("MZ"), bytes.Repeat([]byte{0}, 600)...), 415},
		{"an image over 10 MB", "big.png", pad(pngHead, 10<<20+1024), 413},
		{"a video over 50 MB", "big.mp4", pad(mp4Head, 50<<20+1024), 413},
	} {
		c := c
		s.r.Check(c.name+fmt.Sprintf(" is refused (%d)", c.want), func() (string, error) {
			st, resp := file(c.file, c.body)
			return errMsg(resp), want(st, c.want)
		})
	}
	s.r.Check("a broken multipart body is 400, not 'too large'", func() (string, error) {
		st, resp, _ := s.api.Raw("POST", "/api/v1/disputes/"+disputeID+"/comments", s.tok("client"),
			"multipart/form-data; boundary=XYZ", []byte("--XYZ\r\nContent-Disposition: form-data; name=\"text\"\r\n\r\nhi"))
		return errMsg(resp), want(st, 400)
	})
	s.r.Check("a request body over the 51 MB cap is 413", func() (string, error) {
		st, resp, _ := s.api.Multipart("/api/v1/disputes/"+disputeID+"/comments", s.tok("client"), nil, "huge.mp4", pad(mp4Head, 52<<20))
		return errMsg(resp), want(st, 413)
	})
	s.r.Check("two files in one comment are refused (400)", func() (string, error) {
		st, _, _ := s.api.MultipartFiles("/api/v1/disputes/"+disputeID+"/comments", s.tok("client"), nil, map[string][]byte{"a.png": pngHead, "b.png": pngHead})
		return fmt.Sprint(st), want(st, 400)
	})
	for _, c := range []struct {
		name, file string
		body       []byte
		kind, mime string
	}{
		{"a real PNG", "photo.png", pad(pngHead, 2048), "image", "image/png"},
		{"an MP4 video", "clip.mp4", pad(mp4Head, 4096), "video", "video/mp4"},
	} {
		c := c
		s.r.Check(c.name+" passes validation (stored if S3 is configured, else a clean 502)", func() (string, error) {
			st, resp := file(c.file, c.body)
			switch st {
			case 201:
				d := resp["data"].(map[string]any)
				if d["type"] != c.kind || d["media_type"] != c.mime || d["text"] != "caption" || str(d, "url") == "" {
					return "", fmt.Errorf("data %v", d)
				}
				return "uploaded: " + str(d, "url"), nil
			case 502:
				return "S3 not configured here; upload failed cleanly", nil
			}
			return "", fmt.Errorf("status %d: %s", st, errMsg(resp))
		})
	}
	s.r.Check("failed or refused uploads left no comments behind", func() (string, error) {
		var rows int64
		s.g.Raw(`SELECT COUNT(*) FROM dispute_comments WHERE dispute_id = ? AND type <> 'text'`, disputeID).Scan(&rows)
		got := count()
		extra := got - before
		if int64(extra) != rows {
			return "", fmt.Errorf("list grew by %d but %d media rows exist", extra, rows)
		}
		return fmt.Sprintf("%d media comments stored", rows), nil
	})

	s.r.Section("Deleting comments")
	s.r.Check("the other party can't delete someone else's comment (403)", func() (string, error) {
		st, _, _ := s.api.JSON("DELETE", "/api/v1/disputes/"+disputeID+"/comments/"+c1, s.tok("freelancer"), nil)
		return fmt.Sprint(st), want(st, 403)
	})
	s.r.Check("an outsider learns nothing: 404, not 403", func() (string, error) {
		st, _, _ := s.api.JSON("DELETE", "/api/v1/disputes/"+disputeID+"/comments/"+c1, s.tok("outsider"), nil)
		return fmt.Sprint(st), want(st, 404)
	})
	s.r.Check("deleting without a login is 401", func() (string, error) {
		st, _, _ := s.api.JSON("DELETE", "/api/v1/disputes/"+disputeID+"/comments/"+c1, "", nil)
		return fmt.Sprint(st), want(st, 401)
	})
	s.r.Check("the comment is still there after those attempts", func() (string, error) {
		got := ids(comments(s.listContract("client", "contract_id="+contractID)))
		return "kept", nilIf(len(got) > 0 && got[0] == c1, fmt.Sprint(got))
	})
	s.r.Check("the author deletes their comment (200) and it leaves the list", func() (string, error) {
		st, _, _ := s.api.JSON("DELETE", "/api/v1/disputes/"+disputeID+"/comments/"+c1, s.tok("client"), nil)
		if err := want(st, 200); err != nil {
			return "", err
		}
		got := ids(comments(s.listContract("freelancer", "contract_id="+contractID)))
		return "gone", nilIf(!contains(got, c1) && contains(got, c2), fmt.Sprint(got))
	})
	s.r.Check("deleting it again is 404", func() (string, error) {
		st, _, _ := s.api.JSON("DELETE", "/api/v1/disputes/"+disputeID+"/comments/"+c1, s.tok("client"), nil)
		return fmt.Sprint(st), want(st, 404)
	})
	s.r.Check("a comment id under the wrong dispute is 404", func() (string, error) {
		st, _, _ := s.api.JSON("DELETE", "/api/v1/disputes/00000000-0000-0000-0000-000000000000/comments/"+c2, s.tok("freelancer"), nil)
		return fmt.Sprint(st), want(st, 404)
	})

	s.r.Section("Limits")
	s.r.Check("a party can add 100 comments per dispute, not 101 (429)", func() (string, error) {
		var have int64
		s.g.Raw(`SELECT COUNT(*) FROM dispute_comments WHERE dispute_id = ? AND user_id = ? AND deleted_at IS NULL`, disputeID, s.u["client"].id).Scan(&have)
		for i := int(have); i < 100; i++ {
			if st, resp := s.post(disputeID, "client", fmt.Sprintf("filler %d", i)); st != 201 {
				return "", fmt.Errorf("comment %d: status %d %s", i+1, st, errMsg(resp))
			}
		}
		st, _ := s.post(disputeID, "client", "one too many")
		if err := want(st, 429); err != nil {
			return "", err
		}
		st, _ = s.post(disputeID, "freelancer", "the other side is unaffected")
		return "client capped, freelancer fine", want(st, 201)
	})

	s.r.Section("Two open disputes on one contract")
	s.r.Check("both parties are pointed at the same (newest) dispute", func() (string, error) {
		st, resp, _ := s.api.Form("/api/v1/disputes", s.tok("freelancer"), map[string][]string{
			"contract_id": {contractID}, "reason": {"Client unreachable"}, "description": {"The client stopped replying to messages."},
		})
		if st != 201 {
			return "", fmt.Errorf("status %d: %s", st, errMsg(resp))
		}
		second := str(resp, "data", "id")
		a := str(s.listContract("client", "contract_id="+contractID), "dispute_id")
		b := str(s.listContract("freelancer", "contract_id="+contractID), "dispute_id")
		return second, nilIf(a == second && b == second, fmt.Sprintf("client sees %s, freelancer sees %s, newest is %s", a, b, second))
	})

	s.r.Section("After the dispute is resolved")
	s.r.Check("comments can no longer be added (409) or deleted (409)", func() (string, error) {
		if err := s.g.Exec(`UPDATE disputes SET status = 'resolved' WHERE contract_id = ?`, contractID).Error; err != nil {
			return "", err
		}
		if err := s.g.Exec(`UPDATE contracts SET status = 'active' WHERE id = ?`, contractID).Error; err != nil {
			return "", err
		}
		if st, _ := s.post(disputeID, "client", "too late"); st != 409 {
			return "", fmt.Errorf("add: status %d, want 409", st)
		}
		st, _, _ := s.api.JSON("DELETE", "/api/v1/disputes/"+disputeID+"/comments/"+c2, s.tok("freelancer"), nil)
		return "409", want(st, 409)
	})
	s.r.Check("the contract list no longer shows a dispute", func() (string, error) {
		row := s.listContract("client", "contract_id="+contractID)
		_, has := row["dispute_id"]
		return "absent", nilIf(row != nil && !has, "still present")
	})
	s.r.Check("the resolved dispute keeps its comments for the record", func() (string, error) {
		st, resp, _ := s.api.JSON("GET", "/api/v1/disputes/"+disputeID, s.tok("client"), nil)
		l, _ := dig(resp, "data", "comments").([]any)
		return fmt.Sprint(len(l)), nilIf(st == 200 && len(l) > 0, "no comments")
	})
}

func (s *suite) hardDelete() {
	s.r.Section("Deleting a user removes their dispute comments")
	var admin user
	s.r.Check("an admin permanently deletes the freelancer; no comments or disputes are left behind", func() (string, error) {
		if err := s.register("admin"); err != nil {
			return "", err
		}
		admin = *s.u["admin"]
		s.g.Exec(`INSERT INTO roles (name) VALUES ('admin') ON CONFLICT DO NOTHING`)
		if err := s.g.Exec(`INSERT INTO user_roles (user_id, role_name) VALUES (?, 'admin') ON CONFLICT DO NOTHING`, admin.id).Error; err != nil {
			return "", err
		}
		st, resp, _ := s.api.JSON("POST", "/api/auth/admin/login", "", map[string]any{"email": admin.email, "password": "Password123"})
		if st != 200 {
			return "", fmt.Errorf("admin login %d: %s", st, errMsg(resp))
		}
		tok := str(resp, "tokens", "access_token")
		f := s.u["freelancer"]
		var before int64
		s.g.Raw(`SELECT COUNT(*) FROM dispute_comments WHERE user_id = ?`, f.id).Scan(&before)
		st, resp, _ = s.api.JSON("DELETE", "/api/v1/admin/users/"+f.id, tok, map[string]any{"confirm_email": f.email})
		if st != 200 {
			return "", fmt.Errorf("delete %d: %s", st, errMsg(resp))
		}
		var orphans, mine int64
		s.g.Raw(`SELECT COUNT(*) FROM dispute_comments WHERE user_id = ?`, f.id).Scan(&mine)
		s.g.Raw(`SELECT COUNT(*) FROM dispute_comments dc WHERE NOT EXISTS (SELECT 1 FROM disputes d WHERE d.id = dc.dispute_id)`).Scan(&orphans)
		if mine != 0 || orphans != 0 {
			return "", fmt.Errorf("left %d of the user's comments and %d orphaned comments", mine, orphans)
		}
		return fmt.Sprintf("%d comments by the freelancer removed, 0 orphans", before), nil
	})
	s.g.Exec(`DELETE FROM user_roles WHERE user_id = ?`, admin.id)
}

func contains(l []string, v string) bool {
	for _, x := range l {
		if x == v {
			return true
		}
	}
	return false
}

func want(got, want int) error {
	if got != want {
		return fmt.Errorf("status %d, want %d", got, want)
	}
	return nil
}

func nilIf(ok bool, msg string) error {
	if ok {
		return nil
	}
	return fmt.Errorf("%s", msg)
}

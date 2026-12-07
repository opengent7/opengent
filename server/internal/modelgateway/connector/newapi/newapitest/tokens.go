package newapitest

import (
	"crypto/rand"
	"encoding/json"
	"math/big"
	"net/http"
	"slices"
	"strconv"
	"strings"
)

type TokenRecord struct {
	ID, UserID         int
	Name, Key          string
	Group              string
	RemainQuota        int64
	Unlimited          bool
	ExpiredTime        int64
	ModelLimitsEnabled bool
	ModelLimits        string
	AllowIPs           string
}

var tokenRoutes = map[string]string{
	"search": "api_key:read", "create": "api_key:write", "reveal": "api_key:reveal", "delete": "api_key:write",
}

func tokenOp(r *http.Request) (string, int) {
	p := r.URL.Path
	switch {
	case r.Method == http.MethodGet && p == "/api/token/search":
		return "search", 0
	case r.Method == http.MethodPost && p == "/api/token/":
		return "create", 0
	case r.Method == http.MethodPost && strings.HasPrefix(p, "/api/token/") && strings.HasSuffix(p, "/key"):
		id, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(p, "/api/token/"), "/key"))
		if err != nil {
			return "", 0
		}
		return "reveal", id
	case r.Method == http.MethodDelete && strings.HasPrefix(p, "/api/token/"):
		id, err := strconv.Atoi(strings.TrimPrefix(p, "/api/token/"))
		if err != nil {
			return "", 0
		}
		return "delete", id
	}
	return "", 0
}

func (s *Server) FailTokenOp(op string, status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tokenFail[op] = status
}

func (s *Server) RenameToken(id int, name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.records {
		if s.records[i].ID == id {
			s.records[i].Name = name
		}
	}
}

func (s *Server) TokenRecords() []TokenRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.records)
}

func maskKey(key string) string {
	switch {
	case len(key) <= 4:
		return strings.Repeat("*", len(key))
	case len(key) <= 8:
		return key[:2] + "****" + key[len(key)-2:]
	}
	return key[:4] + "**********" + key[len(key)-4:]
}

func newKey() string {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	var b strings.Builder
	for range 48 {
		n, _ := rand.Int(rand.Reader, big.NewInt(int64(len(alphabet))))
		b.WriteByte(alphabet[n.Int64()])
	}
	return b.String()
}

func (s *Server) tokens(w http.ResponseWriter, r *http.Request, op string, id, user int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if st := s.tokenFail[op]; st != 0 {
		delete(s.tokenFail, op)
		writeJSON(w, st, `{"success":false,"message":"SECRET_TOKEN_ERROR"}`)
		return
	}
	failed := func() { writeJSON(w, http.StatusOK, `{"success":false,"message":"record not found"}`) }
	find := func(id int) int {
		return slices.IndexFunc(s.records, func(t TokenRecord) bool { return t.ID == id && t.UserID == user })
	}
	switch op {
	case "search":
		kw := r.URL.Query().Get("keyword")
		items := []map[string]any{}
		for i := len(s.records) - 1; i >= 0; i-- {
			t := s.records[i]
			if t.UserID != user || (kw != "" && t.Name != kw) {
				continue
			}
			items = append(items, map[string]any{
				"id": t.ID, "user_id": t.UserID, "key": maskKey(t.Key), "status": 1, "name": t.Name, "created_time": 1, "accessed_time": 1,
				"expired_time": t.ExpiredTime, "remain_quota": t.RemainQuota, "unlimited_quota": t.Unlimited,
				"model_limits_enabled": t.ModelLimitsEnabled, "model_limits": t.ModelLimits, "allow_ips": t.AllowIPs, "used_quota": 0,
				"group": t.Group, "cross_group_retry": false, "auto_groups": nil,
			})
		}
		writeData(w, map[string]any{"page": 1, "page_size": 100, "total": len(items), "items": items})
	case "create":
		var in struct {
			Name           string `json:"name"`
			Group          string `json:"group"`
			RemainQuota    int64  `json:"remain_quota"`
			UnlimitedQuota bool   `json:"unlimited_quota"`
			ExpiredTime    int64  `json:"expired_time"`
			ModelLimitsOn  bool   `json:"model_limits_enabled"`
			ModelLimits    string `json:"model_limits"`
			AllowIPs       string `json:"allow_ips"`
		}
		count := 0
		for _, t := range s.records {
			if t.UserID == user {
				count++
			}
		}
		if json.NewDecoder(r.Body).Decode(&in) != nil || len(in.Name) > 50 || (s.opt.MaxUserTokens > 0 && count >= s.opt.MaxUserTokens) {
			writeJSON(w, http.StatusOK, `{"success":false,"message":"cannot create the token"}`)
			return
		}
		s.nextTokenID++
		s.records = append(s.records, TokenRecord{
			ID: s.nextTokenID, UserID: user, Name: in.Name, Key: newKey(), Group: in.Group, RemainQuota: in.RemainQuota,
			Unlimited: in.UnlimitedQuota, ExpiredTime: in.ExpiredTime, ModelLimitsEnabled: in.ModelLimitsOn, ModelLimits: in.ModelLimits,
			AllowIPs: in.AllowIPs,
		})
		writeJSON(w, http.StatusOK, `{"success":true,"message":""}`)
	case "reveal":
		i := find(id)
		if i < 0 {
			failed()
			return
		}
		writeData(w, map[string]any{"key": s.records[i].Key})
	case "delete":
		i := find(id)
		if i < 0 {
			failed()
			return
		}
		s.records = slices.Delete(s.records, i, i+1)
		writeJSON(w, http.StatusOK, `{"success":true,"message":""}`)
	}
}

func (s *Server) recordByKey(key string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.IndexFunc(s.records, func(t TokenRecord) bool { return t.Key == key })
}

func (s *Server) recordName(key string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, t := range s.records {
		if t.Key == key {
			return t.Name
		}
	}
	return ""
}

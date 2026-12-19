package webui

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/HMuSeaB/wbmux/internal/variant"
)

func decodeOptionalProbeFreeReq(w http.ResponseWriter, r *http.Request) (sideFilter variant.ID, err error) {
	if r.Body == nil {
		return "", nil
	}
	raw, rerr := io.ReadAll(http.MaxBytesReader(w, r.Body, 16<<10))
	if rerr != nil {
		return "", rerr
	}
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return "", nil
	}
	if raw[0] != '{' {
		return "", errors.New("请求体必须是 JSON 对象")
	}
	var req struct {
		Side    string `json:"side"`
		Refresh bool   `json:"refresh"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return "", err
	}
	if dec.Decode(new(any)) != io.EOF {
		return "", errors.New("请求体包含多余数据")
	}
	if strings.TrimSpace(req.Side) == "" {
		return "", nil
	}
	parsed, perr := variant.Parse(req.Side)
	if perr != nil {
		return "", errors.New("side 必须是 cn 或 intl")
	}
	return parsed, nil
}

// handleAccountsProbeFree 测试账号池全部账号当前限免模型的连通性。
// POST /api/accounts/probe-free，body 可空或 {"side":"cn"|"intl","refresh":true}。
func (s *Server) handleAccountsProbeFree(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 POST")
		return
	}
	_, derr := decodeOptionalProbeFreeReq(w, r)
	if derr != nil {
		writeErr(w, http.StatusBadRequest, derr.Error())
		return
	}
	writeErr(w, http.StatusForbidden, "已停用会产生计费请求的模型探针；仍可查看只读模型清单。")
}

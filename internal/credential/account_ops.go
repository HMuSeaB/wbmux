package credential

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/HMuSeaB/wbmux/internal/variant"
)

// CredentialOfAccount 把保险库账号转换为通用凭据结构。
func CredentialOfAccount(a Account) Credential {
	return Credential{
		Token:              a.Token,
		UID:                a.UID,
		Nickname:           a.Nickname,
		Domain:             a.Domain,
		ExpiresAtMs:        a.ExpiresAt,
		RefreshExpiresAtMs: a.RefreshExpiresAt,
		RefreshToken:       a.RefreshToken,
	}
}

// FindAccount 在指定档位的账号库中按 ID 或 UID 查找账号。
func FindAccount(probe *variant.Probe, side variant.ID, idOrUID string) (*Account, error) {
	idOrUID = strings.TrimSpace(idOrUID)
	if idOrUID == "" {
		return nil, errors.New("账号 ID 不能为空")
	}
	list, err := ListAccounts(probe, side)
	if err != nil {
		return nil, err
	}
	for i := range list {
		if list[i].ID == idOrUID || list[i].UID == idOrUID {
			acc := list[i]
			return &acc, nil
		}
	}
	return nil, fmt.Errorf("未找到账号 %s（%s 档位）", idOrUID, side)
}

// FindActiveAccount 返回指定档位当前激活的账号；没有则返回 nil。
func FindActiveAccount(probe *variant.Probe, side variant.ID) (*Account, error) {
	list, err := ListAccounts(probe, side)
	if err != nil {
		return nil, err
	}
	for i := range list {
		if list[i].Active {
			acc := list[i]
			return &acc, nil
		}
	}
	return nil, nil
}

// EnsureFreshAccount 返回指定账号；若其 AccessToken 即将在 minTTL 内过期且
// 配有 RefreshToken，则先通过官方刷新接口换新并持久化。
func EnsureFreshAccount(ctx context.Context, client *http.Client, probe *variant.Probe, side variant.ID, accountID string, minTTL time.Duration) (Account, bool, error) {
	acc, err := FindAccount(probe, side, accountID)
	if err != nil {
		return Account{}, false, err
	}
	if strings.TrimSpace(acc.RefreshToken) == "" || acc.ExpiresAt <= 0 {
		return *acc, false, nil
	}
	deadline := time.Now().Add(minTTL).UnixMilli()
	if acc.ExpiresAt > deadline {
		return *acc, false, nil
	}
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	refreshed, err := RefreshAccount(ctx, client, probe, side, acc.ID)
	if err != nil {
		return *acc, false, err
	}
	return *refreshed, true, nil
}

package credential

import (
	"github.com/HMuSeaB/wbmux/internal/config"
	"github.com/HMuSeaB/wbmux/internal/variant"
	"testing"
)

func TestAccountSaveRefusesConflictingIdentity(t *testing.T) {
	defer config.SetRoot(t.TempDir())()
	if _, e := SaveAccount(nil, variant.CN, Account{ID: "acc_other", UID: "original", Token: "old-fixture", RefreshToken: "refresh-fixture"}, true); e != nil {
		t.Fatal(e)
	}
	if _, e := SaveAccount(nil, variant.CN, Account{UID: "other", Token: "new-fixture"}, true); e == nil {
		t.Fatal("merged different identities")
	}
	a, e := ListAccounts(nil, variant.CN)
	if e != nil || len(a) != 1 || a[0].UID != "original" || a[0].Token != "old-fixture" || a[0].RefreshToken != "refresh-fixture" {
		t.Fatal("vault changed")
	}
}

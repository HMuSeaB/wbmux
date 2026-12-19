package credential

import (
	"context"
	"encoding/json"
	"github.com/HMuSeaB/wbmux/internal/config"
	"github.com/HMuSeaB/wbmux/internal/variant"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestReviewRefreshUserAgentAndWaiterIsolation(t *testing.T) {
	defer config.SetRoot(t.TempDir())()
	if _, err := SaveAccount(nil, variant.Intl, Account{
		ID: "one", UID: "one", Token: "orig", RefreshToken: "orig-ref", Domain: "www.workbuddy.ai",
	}, true); err != nil {
		t.Fatal(err)
	}

	started := make(chan struct{}, 2)
	resume := make(chan struct{})
	var gotUA atomic.Value
	var calls atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		gotUA.Store(r.Header.Get("User-Agent"))
		started <- struct{}{}
		<-resume
		res := tokenRefreshResponse{}
		res.Data.AccessToken = "fresh-tok"
		res.Data.RefreshToken = "fresh-ref"
		res.Data.ExpiresIn = 3600
		_ = json.NewEncoder(w).Encode(res)
	}))
	defer ts.Close()
	defer SetAuthRefreshBaseURLForTest(ts.URL)()

	probe := &variant.Probe{Home: `C:\Users\TestUser`, GOOS: "windows"}
	ctx1, cancel1 := context.WithCancel(context.Background())
	ctx2, cancel2 := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel2()

	err1Ch := make(chan error, 1)
	err2Ch := make(chan error, 1)
	go func() {
		_, err := RefreshAccount(ctx1, ts.Client(), probe, variant.Intl, "one")
		err1Ch <- err
	}()
	<-started

	// 第二个调用方并发加入同一 singleflight，随后第一个调用方取消 ctx1
	go func() {
		_, err := RefreshAccount(ctx2, ts.Client(), probe, variant.Intl, "one")
		err2Ch <- err
	}()
	time.Sleep(20 * time.Millisecond)
	cancel1()
	if err1 := <-err1Ch; err1 == nil {
		t.Fatal("cancelled first caller should return context error")
	}

	// 放行上游响应：第二个调用方不应被第一个调用方的取消连累，且总请求数仍为 1
	close(resume)
	if err2 := <-err2Ch; err2 != nil {
		t.Fatalf("second waiter should succeed despite first caller cancellation: %v", err2)
	}
	if calls.Load() != 1 {
		t.Fatalf("expected 1 upstream refresh call, got %d", calls.Load())
	}
	ua, _ := gotUA.Load().(string)
	if !strings.Contains(ua, "Windows NT") {
		t.Fatalf("expected Windows User-Agent when probe.GOOS=windows, got %q", ua)
	}
}

func TestReviewVaultRefusesDamage(t *testing.T) {
	defer config.SetRoot(t.TempDir())()
	a := Account{ID: "one", UID: "one", Token: "fixture"}
	if _, err := SaveAccount(nil, variant.CN, a, true); err != nil {
		t.Fatal(err)
	}
	path, err := accountsFilePath(variant.CN)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"null", "broken", ""} {
		if err := os.WriteFile(path, []byte(bad), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := ListAccounts(nil, variant.CN); err == nil {
			t.Fatal("damaged file accepted")
		}
		if _, err := SaveAccount(nil, variant.CN, a, false); err == nil {
			t.Fatal("damaged file overwritten")
		}
		b, err := os.ReadFile(path)
		if err != nil || string(b) != bad {
			t.Fatal("original changed", err)
		}
	}
	if _, err := ListAccounts(nil, variant.ID("unknown")); err == nil {
		t.Fatal("invalid side accepted")
	}
}

func TestReviewRefreshPreservesLiveIdentity(t *testing.T) {
	for _, mode := range []string{"switch", "delete", "replaced", "overlap"} {
		t.Run(mode, func(t *testing.T) {
			defer config.SetRoot(t.TempDir())()
			for i, id := range []string{"one", "two"} {
				if _, err := SaveAccount(nil, variant.Intl, Account{ID: id, UID: id, Token: "original", RefreshToken: "original-refresh", Domain: "www.workbuddy.ai"}, i == 0); err != nil {
					t.Fatal(err)
				}
			}
			started := make(chan struct{}, 4)
			resume := make(chan struct{})
			var calls atomic.Int32
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				started <- struct{}{}
				<-resume
				res := tokenRefreshResponse{}
				res.Data.AccessToken = "new"
				res.Data.RefreshToken = "rotated"
				res.Data.ExpiresIn = 1000
				_ = json.NewEncoder(w).Encode(res)
			}))
			defer ts.Close()
			defer SetAuthRefreshBaseURLForTest(ts.URL)()
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			done := make(chan error, 2)
			go func() { _, err := RefreshAccount(ctx, ts.Client(), nil, variant.Intl, "one"); done <- err }()
			select {
			case <-started:
			case <-ctx.Done():
				close(resume)
				t.Fatal(ctx.Err())
			}
			var err error
			if mode == "switch" {
				_, err = SwitchAccount(nil, variant.Intl, "two")
			}
			if mode == "delete" {
				err = DeleteAccount(nil, variant.Intl, "one")
			}
			if mode == "replaced" {
				_, err = SaveAccount(nil, variant.Intl, Account{ID: "one", UID: "one", Token: "different", RefreshToken: "different-refresh"}, false)
			}
			if mode == "overlap" {
				// A cancelled caller arriving while the first is blocked must not issue another exchange.
				caller, stop := context.WithCancel(ctx)
				stop()
				_, err = RefreshAccount(caller, ts.Client(), nil, variant.Intl, "one")
				if err == nil {
					close(resume)
					t.Fatal("overlapping caller missed reservation")
				}
				err = nil
			}
			close(resume)
			if err != nil {
				t.Fatal(err)
			}
			err = <-done
			if (mode == "delete" || mode == "replaced") != (err != nil) {
				t.Fatalf("incorrect stale result %v", err)
			}
			rows, err := ListAccounts(nil, variant.Intl)
			if err != nil {
				t.Fatal(err)
			}
			if calls.Load() != 1 {
				t.Fatal("duplicate refresh", calls.Load())
			}
			for _, a := range rows {
				if mode == "switch" && a.Active != (a.ID == "two") {
					t.Fatal("active account changed")
				}
				if mode == "delete" && a.ID == "one" {
					t.Fatal("resurrected deleted account")
				}
				if mode == "replaced" && a.ID == "one" && a.Token != "different" {
					t.Fatal("replaced credentials lost")
				}
			}
		})
	}
}

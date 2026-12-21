package checkin

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/HMuSeaB/wbmux/internal/credential"
	"github.com/HMuSeaB/wbmux/internal/variant"
)

// statusBody 是一份实测形态的状态回话（2026-09-29，国内侧账号）。
const statusBody = `{"code":0,"msg":"OK","requestId":"x","data":{
  "active":true,"today_checked_in":true,"streak_days":14,
  "daily_credit":100,"today_credit":100,"is_streak_day":false,
  "next_streak_day":0,"streak_bonus_days":0,"streak_bonus_credit":0,
  "checkin_dates":["2026-09-29","2026-09-28"],"week_checkin_days":2}}`

// notCheckedInBody 是"今天还没签"的状态回话。
//
// 实测形态（2026-10-01 00:14，跨天之后）：today_checked_in 变 false、
// checkin_dates 里还留着昨天。**服务端按自然日自己重置**，这就是
// "第二天刷新掉状态"的实现——不需要 wbmux 做任何事。
const notCheckedInBody = `{"code":0,"msg":"OK","requestId":"x","data":{
  "active":true,"today_checked_in":false,"streak_days":1,
  "daily_credit":100,"today_credit":100,"is_streak_day":false,
  "next_streak_day":0,"streak_bonus_days":0,"streak_bonus_credit":0,
  "checkin_dates":["2026-09-30"],"week_checkin_days":1}}`

// newDeps 把请求指到假服务器，并给一份假凭据。
//
// 刻意不传 Probe：带了它就会去碰真实文件系统。凭据走 Cred 注入。
func newDeps(t *testing.T, h http.HandlerFunc) (Deps, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return Deps{
		Endpoint: srv.URL,
		Cred: func(*variant.Probe, variant.ID) (credential.Credential, error) {
			return credential.Credential{Token: "test-token-0123456789", UID: "uid-abc"}, nil
		},
	}, srv
}

// reply 造一个固定回话的假服务器。
func reply(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

func TestQueryParsesStatus(t *testing.T) {
	d, _ := newDeps(t, reply(http.StatusOK, statusBody))

	st, err := Query(d, variant.CN)
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if !st.Active || !st.TodayCheckedIn {
		t.Fatalf("active/todayCheckedIn 不对: %+v", st)
	}
	if st.StreakDays != 14 || st.DailyCredit != 100 || st.WeekCheckinDays != 2 {
		t.Fatalf("数值不对: %+v", st)
	}
	if len(st.CheckinDates) != 2 || st.CheckinDates[0] != "2026-09-29" {
		t.Fatalf("日期列表不对: %+v", st.CheckinDates)
	}
}

func TestQueryTreatsNullDataAsInactive(t *testing.T) {
	// 活动没开/账号不在活动范围时，status 接口会回 data:null。
	d, _ := newDeps(t, reply(http.StatusOK, `{"code":0,"msg":"OK","data":null}`))

	st, err := Query(d, variant.CN)
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if st.Active {
		t.Fatalf("data 为 null 时应当报「没开活动」，得到 %+v", st)
	}
}

func TestQueryReportsLoginExpiry(t *testing.T) {
	d, _ := newDeps(t, reply(http.StatusUnauthorized, `{"msg":"unauthorized"}`))

	_, err := Query(d, variant.CN)
	if err == nil {
		t.Fatal("401 应当报错")
	}
	// 401 的对策是重新登录，必须说清楚，不能只说"失败"。
	if !strings.Contains(err.Error(), "401") || !strings.Contains(err.Error(), "重新登录") {
		t.Fatalf("应提示重新登录: %v", err)
	}
}

func TestQueryReportsForbiddenSeparately(t *testing.T) {
	d, _ := newDeps(t, reply(http.StatusForbidden, `{"msg":"nope"}`))

	_, err := Query(d, variant.CN)
	if err == nil {
		t.Fatal("403 应当报错")
	}
	// 403 **不能**被说成"登录过期"：那是权限/业务拒绝，重登没用。
	if strings.Contains(err.Error(), "登录") {
		t.Fatalf("403 不该说成登录失效: %v", err)
	}
	if !strings.Contains(err.Error(), "403") {
		t.Fatalf("应带上状态码: %v", err)
	}
}

func TestRequestsUsePostWithAuthHeaders(t *testing.T) {
	type seen struct {
		method string
		path   string
		auth   string
		uid    string
		ua     string
		length int64
	}
	got := make(chan seen, 2)

	d, srv := newDeps(t, func(w http.ResponseWriter, r *http.Request) {
		got <- seen{r.Method, r.URL.Path, r.Header.Get("Authorization"),
			r.Header.Get("X-User-Id"), r.Header.Get("User-Agent"), r.ContentLength}
		_, _ = io.WriteString(w, `{"code":0,"msg":"OK","data":null}`)
	})
	_ = srv

	if _, err := Query(d, variant.CN); err != nil {
		t.Fatalf("Query: %v", err)
	}

	s := <-got
	if s.method != http.MethodPost {
		t.Fatalf("应当是 POST（实测两个接口都是 POST），得到 %s", s.method)
	}
	if s.path != "/v2/billing/meter/checkin-activity-status" {
		t.Fatalf("路径不对: %s", s.path)
	}
	if s.auth != "Bearer test-token-0123456789" {
		t.Fatalf("鉴权头不对: %q", s.auth)
	}
	if s.uid != "uid-abc" {
		t.Fatalf("X-User-Id 不对: %q", s.uid)
	}
	if s.ua == "" {
		t.Fatal("必须显式带 User-Agent：网关会把缺省 UA 当爬虫拒掉")
	}
	// 实测两个接口都不需要请求体。
	if s.length > 0 {
		t.Fatalf("不该带请求体，得到 %d 字节", s.length)
	}
}

func TestClaimReadsCreditFromData(t *testing.T) {
	d, _ := newDeps(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/billing/meter/daily-checkin":
			_, _ = io.WriteString(w, `{"code":0,"msg":"OK","data":{"credit":100}}`)
		default:
			_, _ = io.WriteString(w, statusBody)
		}
	})

	res, err := Claim(d, variant.CN)
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}
	if res.AlreadyCheckedIn {
		t.Fatal("这是领取成功，不该标成已签过")
	}
	if res.Credit != 100 {
		t.Fatalf("积分不对: %d", res.Credit)
	}
	// 领完应当顺手带回一份新状态，界面才好直接显示新的连签天数。
	if res.Status == nil {
		t.Fatal("应带回领取后的状态")
	}
	if res.Status.StreakDays != 14 {
		t.Fatalf("状态不对: %+v", res.Status)
	}
}

func TestClaimReadsCreditFromTopLevel(t *testing.T) {
	// 积分也可能直接放在顶层：两种都收。
	d, _ := newDeps(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "daily-checkin") {
			_, _ = io.WriteString(w, `{"code":0,"msg":"OK","credit":100}`)
			return
		}
		_, _ = io.WriteString(w, `{"code":0,"msg":"OK","data":null}`)
	})

	res, err := Claim(d, variant.CN)
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}
	if res.AlreadyCheckedIn || res.Credit != 100 {
		t.Fatalf("顶层 credit 应当被认出来: %+v", res)
	}
}

func TestClaimTreatsAlreadyCheckedInAsSuccess(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
	}{
		// 实测的三种"已签"形态都要按正常结果处理。
		{"HTTP 400 + 业务码", http.StatusBadRequest,
			`{"code":10001,"msg":"今天已签到，请明天再来"}`},
		{"HTTP 200 + 业务码", http.StatusOK,
			`{"code":10001,"msg":"今天已签到，请明天再来"}`},
		{"HTTP 200 + data 为 null", http.StatusOK,
			`{"code":0,"msg":"OK","data":null}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d, _ := newDeps(t, reply(tc.status, tc.body))

			res, err := Claim(d, variant.CN)
			if err != nil {
				// 幂等是这套用法的前提：已签过必须是正常结果，不是错误。
				t.Fatalf("已签过不该报错: %v", err)
			}
			if !res.AlreadyCheckedIn {
				t.Fatalf("应标成已签过: %+v", res)
			}
			if res.Credit != 0 {
				t.Fatalf("已签过不该报积分: %d", res.Credit)
			}
			if tc.status == http.StatusBadRequest && !strings.Contains(res.Message, "明天") {
				t.Fatalf("应把后端原话带出来: %q", res.Message)
			}
		})
	}
}

func TestClaimAttachesStatusOnAlreadyCheckedInBranch(t *testing.T) {
	// "已签过"这条分支最该带出的是连签天数——那正是使用者要看的数，
	// 而它只能从状态接口拿。这里确认这条分支也会去查一次。
	d, _ := newDeps(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "daily-checkin") {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"code":10001,"msg":"今天已签到，请明天再来"}`)
			return
		}
		_, _ = io.WriteString(w, statusBody)
	})

	res, err := Claim(d, variant.CN)
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}
	if !res.AlreadyCheckedIn {
		t.Fatalf("应标成已签过: %+v", res)
	}
	if res.Status == nil {
		t.Fatal("已签过分支也应带回状态（连签天数是最该显示的）")
	}
	if res.Status.StreakDays != 14 {
		t.Fatalf("状态不对: %+v", res.Status)
	}
}

func TestClaimRejectsUnknownShapeInsteadOfClaimingSuccess(t *testing.T) {
	// HTTP 200、业务码正常，但没有 credit 也不是空 data。
	// 这既不是成功也不是"已签"，必须报错——猜成"已签"的话用户会以为签了、
	// 其实没领到，而且永远不会再查。
	d, _ := newDeps(t, reply(http.StatusOK, `{"code":0,"msg":"OK","data":{"weird":1}}`))

	_, err := Claim(d, variant.CN)
	if err == nil {
		t.Fatal("形状不认识时应当报错，不能猜")
	}
	if !strings.Contains(err.Error(), "credit") {
		t.Fatalf("应指出缺了什么: %v", err)
	}
}

func TestClaimSurfacesBusinessErrorCode(t *testing.T) {
	d, _ := newDeps(t, reply(http.StatusOK, `{"code":50000,"msg":"activity ended"}`))

	_, err := Claim(d, variant.CN)
	if err == nil {
		t.Fatal("业务错误码应当报错")
	}
	// 靠 BizError 的码分支，而不是匹配文案——文案会变，码不会。
	var biz *BizError
	if !errors.As(err, &biz) {
		t.Fatalf("应当是 BizError，得到 %T: %v", err, err)
	}
	if biz.Code != 50000 || !strings.Contains(err.Error(), "activity ended") {
		t.Fatalf("业务码与文案都要带出: %+v", biz)
	}
}

func TestCredentialFailureSkipsTheRequest(t *testing.T) {
	hit := false
	d, _ := newDeps(t, func(w http.ResponseWriter, r *http.Request) {
		hit = true
	})
	d.Cred = func(*variant.Probe, variant.ID) (credential.Credential, error) {
		return credential.Credential{}, errors.New("凭据没解开")
	}

	if _, err := Query(d, variant.CN); err == nil {
		t.Fatal("凭据失败应当报错")
	}
	if hit {
		t.Fatal("凭据拿不到时不该发请求")
	}
}

func TestEmptyTokenIsRejectedBeforeRequest(t *testing.T) {
	hit := false
	d, _ := newDeps(t, func(w http.ResponseWriter, r *http.Request) { hit = true })
	d.Cred = func(*variant.Probe, variant.ID) (credential.Credential, error) {
		return credential.Credential{UID: "u"}, nil // 有 uid 没 token
	}

	if _, err := Query(d, variant.CN); err == nil {
		t.Fatal("空令牌应当报错")
	}
	if hit {
		t.Fatal("没有令牌就不该发请求")
	}
}

func TestEndpointComesFromProductConfigWhenNotOverridden(t *testing.T) {
	// 不覆盖 Endpoint 时应取档位的产品配置端点，而不是本文件里再抄一份域名。
	d := Deps{}
	got, err := d.endpoint(variant.CN)
	if err != nil {
		t.Fatalf("endpoint: %v", err)
	}
	b, err := variant.Get(variant.CN)
	if err != nil {
		t.Fatalf("variant.Get: %v", err)
	}
	if got != b.Endpoint {
		t.Fatalf("应取产品配置端点 %s，得到 %s", b.Endpoint, got)
	}
	if strings.HasSuffix(got, "/") {
		t.Fatalf("末尾不该带斜杠: %s", got)
	}
}

func TestSummarizeTruncatesAndFlattens(t *testing.T) {
	long := strings.Repeat("a", 400)
	got := summarize([]byte(long))
	if len(got) > 170 || !strings.HasSuffix(got, "…") {
		t.Fatalf("应当截断: %d 字符", len(got))
	}
	if strings.Contains(got, "\n") {
		t.Fatal("应当把换行压平")
	}
	if summarize(nil) != "（空正文）" {
		t.Fatalf("空正文应有明确表示: %q", summarize(nil))
	}
}

// ---------- 自动签到（打开界面时跑的那条路）----------

// TestAutoClaimSkipsWhenAlreadyCheckedIn 钉住"已签过就一个领取请求都不发"。
//
// 这是自动签到与手动的最大区别：手动点按钮是无条件领（接口幂等，多打一次无害），
// 自动签在打开页面时就跑，同一个页面被刷新几次就打几次。所以**必须在服务端**
// 先看状态、不该领就早退——不能指望前端只调一次。
func TestAutoClaimSkipsWhenAlreadyCheckedIn(t *testing.T) {
	var claimHits int
	d, _ := newDeps(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/billing/meter/daily-checkin":
			claimHits++
			_, _ = io.WriteString(w, `{"code":0,"msg":"OK","data":{"credit":100}}`)
		default:
			_, _ = io.WriteString(w, statusBody)
		}
	})

	res, err := AutoClaim(d, variant.CN)
	if err != nil {
		t.Fatalf("AutoClaim: %v", err)
	}
	if claimHits != 0 {
		t.Fatalf("今天已签，不该发领取请求，实际发了 %d 次", claimHits)
	}
	if res.Skipped != "already" {
		t.Fatalf("Skipped 应为 already，实际 %q", res.Skipped)
	}
	if res.Result != nil {
		t.Fatal("跳过时不该带 Result")
	}
	if res.Status == nil || !res.Status.TodayCheckedIn {
		t.Fatalf("应带回状态且标明今天已签，实际 %+v", res.Status)
	}
	if res.Note == "" {
		t.Fatal("跳过时也要有给用户看的说明——不然界面上只会显示'已签到'，看不出为什么没领")
	}
}

// TestAutoClaimClaimsWhenNotCheckedIn 是正向路径：今天没签就真的领。
func TestAutoClaimClaimsWhenNotCheckedIn(t *testing.T) {
	var claimHits int
	d, _ := newDeps(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/billing/meter/daily-checkin":
			claimHits++
			_, _ = io.WriteString(w, `{"code":0,"msg":"OK","data":{"credit":100}}`)
		default:
			_, _ = io.WriteString(w, notCheckedInBody)
		}
	})

	res, err := AutoClaim(d, variant.CN)
	if err != nil {
		t.Fatalf("AutoClaim: %v", err)
	}
	if claimHits != 1 {
		t.Fatalf("今天没签应当领一次，实际发了 %d 次", claimHits)
	}
	if res.Result == nil || res.Result.Credit != 100 {
		t.Fatalf("应领到 100 积分，实际 %+v", res.Result)
	}
	if res.Skipped != "" {
		t.Fatalf("真的领了就不该有 Skipped，实际 %q", res.Skipped)
	}
}

// TestAutoClaimSkipsWhenInactive 钉住"没开活动"那条路：不领、也不算错。
//
// 活动下线/账号不在活动范围时状态接口会回 data:null（见
// TestQueryTreatsNullDataAsInactive）。那是**正常**结果，自动签不该把它当
// 失败，更不该盲发一次领取。
func TestAutoClaimSkipsWhenInactive(t *testing.T) {
	var claimHits int
	d, _ := newDeps(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v2/billing/meter/daily-checkin" {
			claimHits++
		}
		_, _ = io.WriteString(w, `{"code":0,"msg":"OK","data":null}`)
	})

	res, err := AutoClaim(d, variant.CN)
	if err != nil {
		t.Fatalf("没开活动不该报错，实际 %v", err)
	}
	if claimHits != 0 {
		t.Fatalf("没开活动不该发领取请求，实际 %d 次", claimHits)
	}
	if res.Skipped != "inactive" {
		t.Fatalf("Skipped 应为 inactive，实际 %q", res.Skipped)
	}
}

// TestAutoClaimDoesNotClaimWhenStatusUnavailable 是这条链上最要紧的一条。
//
// 查不到状态可能是没登录、断网、或者接口变了。此时**绝不能盲发领取**：
// 要么白跑一趟，要么把真正的错误信息淹没在"领取失败"里。
// 所以它必须是"什么都不做 + 如实说明"，而不是抛错、也不是猜一个结果。
func TestAutoClaimDoesNotClaimWhenStatusUnavailable(t *testing.T) {
	var claimHits int
	d, _ := newDeps(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v2/billing/meter/daily-checkin" {
			claimHits++
			_, _ = io.WriteString(w, `{"code":0,"msg":"OK","data":{"credit":100}}`)
			return
		}
		// 状态接口 401：登录态失效。
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"code":401,"msg":"unauthorized"}`)
	})

	res, err := AutoClaim(d, variant.CN)
	if err != nil {
		t.Fatalf("查不到状态不该报错（界面会显示出来），实际 %v", err)
	}
	if claimHits != 0 {
		t.Fatalf("状态都读不到，绝不能盲发领取；实际发了 %d 次", claimHits)
	}
	if res.Skipped != "unavailable" {
		t.Fatalf("Skipped 应为 unavailable，实际 %q", res.Skipped)
	}
	if res.Status != nil {
		t.Fatal("没查到状态就不该带 Status")
	}
	if res.Note == "" {
		t.Fatal("应说明为什么没自动领")
	}
}

// ---------- 国际版（WorkBuddy AI）签到 ----------

// intlCheckedInBody 是 2026-12-21 实测的国际侧状态回话（已签当天，节选字段）。
const intlCheckedInBody = `{"code":0,"msg":"OK","requestId":"x","data":{
  "active":true,"today_checked_in":true,"daily_credit":25,"today_credit":25,
  "total_credits":25,"cumulative_days":1,"streak_days":1,"checkin_dates":["2026-12-21"],
  "start_time":"2026-12-10 00:00:00","end_time":"2026-12-31 23:59:59",
  "milestones":[{"days":3,"type":"cumulative","credit":50,"claimed":false},
                {"days":7,"type":"cumulative","credit":50,"claimed":false},
                {"days":14,"type":"cumulative","credit":100,"claimed":false}],
  "bonus_credit":0,"tomorrow_credit":25}}`

func TestQueryParsesIntlStatusFields(t *testing.T) {
	d, _ := newDeps(t, reply(http.StatusOK, intlCheckedInBody))

	st, err := Query(d, variant.Intl)
	if err != nil {
		t.Fatalf("Query(intl): %v", err)
	}
	if !st.Active || !st.TodayCheckedIn {
		t.Fatalf("国际侧 active/todayCheckedIn 不对: %+v", st)
	}
	if st.DailyCredit != 25 || st.TodayCredit != 25 || st.StreakDays != 1 {
		t.Fatalf("国际侧基础数值不对: %+v", st)
	}
	if st.CumulativeDays != 1 || st.TotalCredits != 25 || st.TomorrowCredit != 25 {
		t.Fatalf("国际侧累计字段没解析对: %+v", st)
	}
	if len(st.Milestones) != 3 || st.Milestones[0].Days != 3 || st.Milestones[0].Credit != 50 || st.Milestones[2].Days != 14 {
		t.Fatalf("累计里程碑没解析对: %+v", st.Milestones)
	}
	if len(st.CheckinDates) != 1 || st.CheckinDates[0] != "2026-12-21" {
		t.Fatalf("签到日期没解析对: %+v", st.CheckinDates)
	}
}

func TestIntlRequestsCarryDesktopHeadersAndJSONBody(t *testing.T) {
	type seen struct {
		path, auth, uid, ua          string
		domain, prod, ver, plat, rid string
		length                       int64
		body                         string
	}
	ch := make(chan seen, 1)
	d, _ := newDeps(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		ch <- seen{
			path: r.URL.Path, auth: r.Header.Get("Authorization"), uid: r.Header.Get("X-User-Id"),
			ua: r.Header.Get("User-Agent"), domain: r.Header.Get("X-Domain"),
			prod: r.Header.Get("X-Client-Product"), ver: r.Header.Get("X-Client-Version"),
			plat: r.Header.Get("X-Client-Platform"), rid: r.Header.Get("X-Request-ID"),
			length: r.ContentLength, body: string(b),
		}
		_, _ = io.WriteString(w, intlCheckedInBody)
	})
	d.Cred = func(*variant.Probe, variant.ID) (credential.Credential, error) {
		return credential.Credential{Token: "tok-intl", UID: "uid-intl", Domain: "www.workbuddy.ai"}, nil
	}

	if _, err := Query(d, variant.Intl); err != nil {
		t.Fatalf("Query(intl): %v", err)
	}
	s := <-ch
	if s.path != "/v2/billing/meter/checkin-activity-status" {
		t.Fatalf("国际侧路径不对: %s", s.path)
	}
	if s.auth != "Bearer tok-intl" || s.uid != "uid-intl" {
		t.Fatalf("鉴权头不对: auth=%q uid=%q", s.auth, s.uid)
	}
	if !strings.Contains(s.ua, "WorkBuddyAI/") {
		t.Fatalf("国际侧应当带 WorkBuddyAI 桌面端 UA，得到 %q", s.ua)
	}
	if s.domain != "www.workbuddy.ai" || s.prod != "workbuddy-ai" || s.ver == "" || s.plat == "" {
		t.Fatalf("国际侧客户端头不齐: domain=%q prod=%q ver=%q plat=%q", s.domain, s.prod, s.ver, s.plat)
	}
	if len(s.rid) != 32 {
		t.Fatalf("X-Request-ID 应为 32 位 hex，得到 %q", s.rid)
	}
	if s.body != "{}" {
		t.Fatalf("国际侧请求体应为 {}，得到 %q（长度 %d）", s.body, s.length)
	}
}

func TestClaimReadsIntlCredit(t *testing.T) {
	// 2026-12-21 实测的国际侧领取回话。
	const claimBody = `{"code":0,"msg":"OK","requestId":"x","data":{
  "credit":25,"daily_credit":25,"bonus_credit":0,"streak_days":1,"cumulative_days":1,
  "is_streak_day":false,"server_time":"2026-12-21 11:42:27","tomorrow_credit":25}}`
	d, _ := newDeps(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "daily-checkin") {
			_, _ = io.WriteString(w, claimBody)
			return
		}
		_, _ = io.WriteString(w, intlCheckedInBody)
	})

	res, err := Claim(d, variant.Intl)
	if err != nil {
		t.Fatalf("Claim(intl): %v", err)
	}
	if res.AlreadyCheckedIn || res.Credit != 25 {
		t.Fatalf("国际侧领取结果不对: %+v", res)
	}
	if res.Status == nil || res.Status.CumulativeDays != 1 {
		t.Fatalf("领完应带回国际侧新状态: %+v", res.Status)
	}
}

func TestClaimFallsBackToDailyPlusBonusCredit(t *testing.T) {
	// 个别版本只在 data 里给 daily_credit / bonus_credit，不给合计的 credit。
	d, _ := newDeps(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "daily-checkin") {
			_, _ = io.WriteString(w, `{"code":0,"msg":"OK","data":{"daily_credit":25,"bonus_credit":5}}`)
			return
		}
		_, _ = io.WriteString(w, `{"code":0,"msg":"OK","data":null}`)
	})

	res, err := Claim(d, variant.Intl)
	if err != nil {
		t.Fatalf("Claim(intl): %v", err)
	}
	if res.AlreadyCheckedIn || res.Credit != 30 {
		t.Fatalf("应按 daily_credit + bonus_credit 合计为 30，得到 %+v", res)
	}
}

func TestClaimTreatsIntlAlreadyCheckedInCodes(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"国际侧实测 10001 + HTTP 400", http.StatusBadRequest,
			`{"code":10001,"msg":"今天已签到，请明天再来"}`},
		{"历史/其他版本 1001", http.StatusBadRequest,
			`{"code":1001,"msg":"今天已签到，请明天再来"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, _ := newDeps(t, func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "daily-checkin") {
					w.WriteHeader(tc.status)
					_, _ = io.WriteString(w, tc.body)
					return
				}
				_, _ = io.WriteString(w, intlCheckedInBody)
			})
			res, err := Claim(d, variant.Intl)
			if err != nil {
				t.Fatalf("已签过不该报错: %v", err)
			}
			if !res.AlreadyCheckedIn || res.Credit != 0 {
				t.Fatalf("应标成已签过且不报积分: %+v", res)
			}
			if res.Status == nil || !res.Status.TodayCheckedIn {
				t.Fatalf("已签过分支也应带回状态: %+v", res.Status)
			}
		})
	}
}

func TestIntlStatusFallsBackWhenV2NotFound(t *testing.T) {
	paths := make(chan string, 4)
	d, _ := newDeps(t, func(w http.ResponseWriter, r *http.Request) {
		paths <- r.URL.Path
		switch r.URL.Path {
		case "/v2/billing/meter/checkin-activity-status":
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, "404 page not found")
		case "/billing/meter/checkin-activity-status":
			_, _ = io.WriteString(w, intlCheckedInBody)
		default:
			http.NotFound(w, r)
		}
	})

	st, err := Query(d, variant.Intl)
	if err != nil {
		t.Fatalf("Query(intl) 回退后应成功: %v", err)
	}
	if !st.Active {
		t.Fatalf("回退路径拿到的状态应有效: %+v", st)
	}
	close(paths)
	var got []string
	for p := range paths {
		got = append(got, p)
	}
	if len(got) != 2 || got[0] != "/v2/billing/meter/checkin-activity-status" || got[1] != "/billing/meter/checkin-activity-status" {
		t.Fatalf("应当先试 /v2 再回退到不带 /v2 的路径，实际: %v", got)
	}
}

func TestInactiveBusinessCodesAreNotErrors(t *testing.T) {
	// 状态接口用业务码表达"活动没开"：按 active=false 处理，而不是报错。
	for _, code := range []string{"1003", "12302"} {
		d, _ := newDeps(t, reply(http.StatusOK, `{"code":`+code+`,"msg":"活动未开始"}`))
		st, err := Query(d, variant.Intl)
		if err != nil {
			t.Fatalf("code %s 不应报错: %v", code, err)
		}
		if st.Active {
			t.Fatalf("code %s 应视为没开活动: %+v", code, st)
		}
	}
	// 领取时遇到同一个码：报一句人能看懂的话，而不是"领取成功"。
	d, _ := newDeps(t, reply(http.StatusOK, `{"code":1003,"msg":"活动未开始"}`))
	_, err := Claim(d, variant.Intl)
	if err == nil || !strings.Contains(err.Error(), "没有开签到活动") {
		t.Fatalf("领取遇活动未开应给出明确错误，得到 %v", err)
	}
}

package usprivacyrequests_test

import (
	"context"
	"math"
	"strings"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/laraveltest"
	"go.laravel.com/schema"

	"github.com/jeffersongoncalves/laravel-go-privacy"
	usprivacy "github.com/jeffersongoncalves/laravel-go-us-privacy"
	requests "github.com/jeffersongoncalves/laravel-go-us-privacy-requests"
)

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func ok(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func newApp(t *testing.T) (*laraveltest.Client, context.Context, *requests.Package) {
	t.Helper()
	client := laraveltest.New(t, laravel.Options{
		Drivers: []db.Driver{sqlite.Driver},
		Packages: []laravel.Package{
			usprivacy.New(func(cfg *usprivacy.Config) {
				cfg.Models = []privacy.Model{
					{Name: "User", Table: "users", Fields: []privacy.Field{{Column: "email", Anonymize: privacy.Mask}}},
					{Name: "Order", Table: "orders", Fields: []privacy.Field{{Column: "address"}}},
				}
			}),
			requests.New(func(cfg *requests.Config) {
				cfg.Related = []requests.Related{{Model: "Order", Column: "user_id"}}
			}),
		},
	}, laraveltest.Env(map[string]string{
		"APP_KEY":                           "base64:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=",
		"DATABASE_URL":                      "sqlite::memory:",
		"US_PRIVACY_REQUESTS_FALLBACK_DAYS": "0",
	}), laraveltest.RefreshDatabase, laraveltest.FakeDisk())
	ctx := client.Context()
	return client, ctx, requests.From(ctx)
}

func days(r requests.Request, until time.Time) int {
	return int(math.Round(until.Sub(r.CreatedAt).Hours() / 24))
}

func TestAccessExportsAndDeleteErases(t *testing.T) {
	client, ctx, reqs := newApp(t)
	for _, err := range []error{
		schema.Create(ctx, "users", func(t *schema.Blueprint) { t.ID(); t.String("email").Nullable() }),
		schema.Create(ctx, "orders", func(t *schema.Blueprint) {
			t.ID()
			t.BigInteger("user_id")
			t.String("address").Nullable()
		}),
		db.Table("users").Insert(ctx, db.Values{"email": "ana@example.com"}),
		db.Table("orders").Insert(ctx, db.Values{"user_id": 1, "address": "1 Main St"}),
	} {
		ok(t, err)
	}
	ana := privacy.NewSubject("User", 1)

	access := must(reqs.Open(ctx, requests.Access, nil, requests.Requester{}, "va"))
	if *access.State != "VA" || !access.IsRightGranted(ctx) {
		t.Errorf("access = %+v", access)
	}
	if reqs.Fulfil(ctx, &access, "") == nil {
		t.Error("not authenticated yet")
	}
	ok(t, reqs.Verify(ctx, &access, &ana))
	ok(t, reqs.Fulfil(ctx, &access, "Sent by email"))
	if access.ExportPath == nil || *access.ExportPath != "us-privacy/requests/request-1.json" {
		t.Errorf("export path = %v", access.ExportPath)
	}
	if file := must(client.Disk("local").Get(ctx, *access.ExportPath)); !strings.Contains(string(file), "1 Main St") {
		t.Errorf("file = %s", file)
	}

	del := must(reqs.Open(ctx, requests.Delete, &ana, requests.Requester{}, ""))
	ok(t, reqs.Verify(ctx, &del, nil))
	ok(t, reqs.Fulfil(ctx, &del, ""))
	data := must(reqs.Export(ctx, ana))
	if data["User"][0]["email"] != "a**************" || data["Order"][0]["address"] != nil {
		t.Errorf("erased = %v", data)
	}

	if third := must(reqs.Open(ctx, requests.ThirdParties, nil, requests.Requester{}, "VA")); third.IsRightGranted(ctx) {
		t.Error("not a Virginia right")
	}
	if third := must(reqs.Open(ctx, requests.ThirdParties, nil, requests.Requester{}, "OR")); !third.IsRightGranted(ctx) {
		t.Error("an Oregon right")
	}
}

func TestDeadlinesFollowTheStateLaw(t *testing.T) {
	client, ctx, reqs := newApp(t)
	va := must(reqs.Open(ctx, requests.Correct, nil, requests.Requester{}, "VA"))
	if days(va, va.DueAt) != 45 {
		t.Errorf("VA = %d days", days(va, va.DueAt))
	}
	ok(t, reqs.Extend(ctx, &va, "Reasonably necessary"))
	if days(va, va.DueAt) != 90 || reqs.Extend(ctx, &va, "Again") == nil {
		t.Error("extended once")
	}
	if ia := must(reqs.Open(ctx, requests.Access, nil, requests.Requester{}, "IA")); days(ia, ia.DueAt) != 90 {
		t.Error("Iowa: 90 days")
	}
	if unknown := must(reqs.Open(ctx, requests.Access, nil, requests.Requester{}, "")); days(unknown, unknown.DueAt) != 45 {
		t.Error("strictest")
	}
	if ca := must(reqs.Open(ctx, requests.Access, nil, requests.Requester{}, "CA")); days(ca, ca.DueAt) != 0 {
		t.Error("fallback deadline")
	}
	client.Travel(time.Minute)
	if n := len(must(requests.Overdue(ctx))); n != 1 {
		t.Errorf("overdue = %d", n)
	}
	client.Command("us-privacy:requests-overdue").AssertSuccessful().AssertErrorOutputContains("1 overdue consumer request(s)")
}

func TestAppeals(t *testing.T) {
	_, ctx, reqs := newApp(t)
	utah := must(reqs.Open(ctx, requests.Delete, nil, requests.Requester{}, "UT"))
	if reqs.Appeal(ctx, &utah, "") == nil {
		t.Error("not answered yet")
	}
	ok(t, reqs.Reject(ctx, &utah, "Identity not verified"))
	if reqs.Appeal(ctx, &utah, "") == nil {
		t.Error("Utah has no appeals")
	}

	va := must(reqs.Open(ctx, requests.Delete, nil, requests.Requester{}, "VA"))
	ok(t, reqs.Reject(ctx, &va, "Exempt"))
	ok(t, reqs.Appeal(ctx, &va, "I disagree"))
	if va.Status != requests.Appealed || days(va, *va.AppealDueAt) != 60 {
		t.Errorf("va = %+v", va)
	}
	if reqs.ExtendAppeal(ctx, &va, "x") == nil || reqs.Appeal(ctx, &va, "") == nil {
		t.Error("Virginia: no extension; already appealed")
	}
	ok(t, reqs.DecideAppeal(ctx, &va, false, "Denied. Contact the Virginia attorney general."))
	if va.Status != requests.Rejected || *va.AppealResult != "denied" {
		t.Errorf("denied = %+v", va)
	}

	co := must(reqs.Open(ctx, requests.Access, nil, requests.Requester{}, "CO"))
	ok(t, reqs.Complete(ctx, &co, "Partial answer"))
	ok(t, reqs.Appeal(ctx, &co, ""))
	if days(co, *co.AppealDueAt) != 45 {
		t.Error("Colorado: 45 days")
	}
	ok(t, reqs.ExtendAppeal(ctx, &co, "Complex"))
	if days(co, *co.AppealDueAt) != 105 || len(must(requests.AppealOverdue(ctx))) != 0 {
		t.Error("Colorado: +60 days")
	}
	ok(t, reqs.DecideAppeal(ctx, &co, true, "Granted"))
	if co.Status != requests.Pending || !co.DueAt.Equal(*co.AppealDueAt) || co.CompletedAt != nil {
		t.Errorf("granted = %+v", co)
	}
}

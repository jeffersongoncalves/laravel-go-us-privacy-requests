![Laravel Go US Privacy Requests](banners/laravel-go-us-privacy-requests.png)

# Laravel Go US Privacy Requests

[![Release](https://img.shields.io/github/v/release/jeffersongoncalves/laravel-go-us-privacy-requests?style=flat-square)](https://github.com/jeffersongoncalves/laravel-go-us-privacy-requests/releases)
[![Tests](https://img.shields.io/github/actions/workflow/status/jeffersongoncalves/laravel-go-us-privacy-requests/tests.yml?branch=main&label=tests&style=flat-square)](https://github.com/jeffersongoncalves/laravel-go-us-privacy-requests/actions/workflows/tests.yml)
[![License](https://img.shields.io/github/license/jeffersongoncalves/laravel-go-us-privacy-requests?style=flat-square)](LICENSE.md)

US state privacy consumer requests for [Laravel for Go](https://go.laravel.com): open a request with the consumer's state, whose law ([laravel-go-us-privacy](https://github.com/jeffersongoncalves/laravel-go-us-privacy)) sets the deadline, its one extension and the appeal window; authenticate the requester, fulfil access and portability (a JSON export on a disk) or deletion (the privacy engine's anonymization) on its own, answer the others by hand, handle appeals of refusals and list overdue requests and appeals (`us-privacy:requests-overdue`). Opt-outs need no authentication: see [laravel-go-us-privacy-opt-out](https://github.com/jeffersongoncalves/laravel-go-us-privacy-opt-out).

Go port of [jeffersongoncalves/laravel-us-privacy-requests](https://github.com/jeffersongoncalves/laravel-us-privacy-requests).

> Laravel for Go is in beta (0.x). This module follows it and may break with it until 1.0.

## Installation

```bash
go get github.com/jeffersongoncalves/laravel-go-us-privacy-requests
```

Register it next to `usprivacy.New` (the models it exports and erases, and the state rules). It adds the `us_privacy_consumer_requests` migration and `us-privacy:requests-overdue`.

```go
import (
	usprivacy "github.com/jeffersongoncalves/laravel-go-us-privacy"
	requests "github.com/jeffersongoncalves/laravel-go-us-privacy-requests"
)

laravel.Options{
	Packages: []laravel.Package{
		usprivacy.New(func(cfg *usprivacy.Config) { cfg.Models = models }),
		requests.New(func(cfg *requests.Config) {
			cfg.Related = []requests.Related{{Model: "Order", Column: "user_id"}}
		}),
	},
}
```

| Env | Default | |
|---|---|---|
| `US_PRIVACY_REQUESTS_FALLBACK_DAYS` | `45` | Deadline for a state without a law in force (the others follow their law) |
| `US_PRIVACY_REQUESTS_DISK` | default disk | Where exports are written: keep it private |
| `US_PRIVACY_REQUESTS_DIRECTORY` | `us-privacy/requests` | |

## Usage

```go
reqs := requests.From(ctx)
r, err := reqs.Open(ctx, requests.Access, nil, requests.Requester{Email: "ana@example.com"}, "CO")
r.IsRightGranted(ctx)                    // the state law grants it
reqs.Verify(ctx, &r, &ana)               // authenticate, attach the consumer
reqs.Fulfil(ctx, &r, "Sent by email")    // export (access, portability) or erase (delete)
reqs.Extend(ctx, &r, "Reasonably necessary") // once, by the state's extension
reqs.Complete(ctx, &r, "...")            // correct, third parties, profiling: by hand
reqs.Reject(ctx, &r, "Exempt")

reqs.Appeal(ctx, &r, "I disagree")       // not in Utah and Iowa
reqs.ExtendAppeal(ctx, &r, "Complex")    // Colorado, Oregon, Minnesota
reqs.DecideAppeal(ctx, &r, false, "Denied. Contact the attorney general.")

requests.Overdue(ctx)
requests.AppealOverdue(ctx)
```

Errors come back as `error`: closed, unverified or by-hand requests, a request without a consumer, no appeal in the state, a second extension, query and storage failures.

## Testing

```bash
go test ./...
```

## License

The MIT License (MIT). See [LICENSE](LICENSE.md).

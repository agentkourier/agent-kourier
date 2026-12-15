# Browser test of agent-kourier ui

`ui.spec.ts` opens the page of `agent-kourier ui` in Chromium with Playwright. Each test starts
`bin/agent-kourier ui --no-open --port 0` over a directory that does not exist yet, reads the address from the
command's first line, and sends it SIGTERM at the end, which must exit 0. It builds nothing: run `make build` first.
`.github/workflows/ui-browser.yml` runs it in CI when the page and its server (`internal/authoring`), the command
(`cmd/agent-kourier/ui*.go`), the recipes' `kourier/` files or the example events (`internal/samples`) the binary
carries, `go.mod`, `go.sum`, this directory or the workflow changes; it is not a required check.

Run it locally, from this directory, with Node 20 or later:

```sh
make -C ../.. build
npm ci --ignore-scripts
npx playwright install chromium   # once: Playwright's own Chromium build, into its cache
npx playwright test
```

The address carries the run's token. The config turns off the trace, which records it; the test gives it to the page
only as an argument of `page.evaluate`, whose errors and call log print no argument, and prints it nowhere. Turning on
the trace or the HTML report, or setting `DEBUG=pw:*`, may store or print it.

Test settings (`playwright.config.ts`, `ui.spec.ts`): 30 s per test, 10 s for each expectation, 10 s for the command
to print its address, and 15 s for it to exit after SIGTERM (its own drain of requests in flight is 10 s), after which
it is killed. No test is retried.

`@playwright/test` is pinned exactly, at the version `docs/brand/film/package.json` pins for `playwright`, and
Renovate does not update it (`renovate.json` ignores `**/test/**` and enables no npm manager): move both pins by hand,
together, and regenerate the lockfile with `npm install --package-lock-only`.

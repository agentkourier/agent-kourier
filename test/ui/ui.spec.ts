// Opens agent-kourier ui's page in Chromium, against the binary `make build` writes, over a directory that does not
// exist yet. Each test starts its own server, so that each starts from the start screen.
//
// The page's address holds the run's token in its fragment (#t=<token>). Nothing here prints it: the address goes to no
// Playwright call that echoes its arguments in an error or a call log (see openPage), the config turns off the trace,
// which records it, and every text a failure prints from the server or the page has anything shaped like a token taken
// out.
import { spawn, type ChildProcess } from 'node:child_process';
import { existsSync } from 'node:fs';
import { mkdtemp, readdir, readFile, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import path from 'node:path';
import { createInterface } from 'node:readline';
import { test as base, expect, type Locator, type Page } from '@playwright/test';

const binary = path.resolve(__dirname, '..', '..', 'bin', 'agent-kourier');

// How long the command may take to print its address, and to exit once it is told to stop (its own drain is 10 s).
const startTimeout = 10_000;
const stopTimeout = 15_000;

// The command's first line: the page's address, with the token.
const firstLinePattern = /^agent-kourier ui \(experimental\): (http:\/\/127\.0\.0\.1:\d+\/#t=[0-9a-f]{64})$/;

// scrub takes anything shaped like the run's token out of text that a failure may print.
function scrub(text: string): string {
  return text.replace(/[0-9a-f]{64}/g, '[token]');
}

type UI = {
  // dir is the directory the command was given; it does not exist until a save makes it.
  dir: string;
  // problems is what the page reported that it should not have: console errors, uncaught errors, policy violations.
  problems: string[];
};

// Server is a running agent-kourier ui. stop sends it SIGTERM and returns how it ended: "exit <code>" or the signal.
type Server = { address: string; stop: () => Promise<string>; stderr: () => string };

async function startServer(dir: string): Promise<Server> {
  if (!existsSync(binary)) {
    throw new Error(`${binary} does not exist: run make build at the repository's root first`);
  }
  const child = spawn(binary, ['ui', '--no-open', '--port', '0', '--config', dir], {
    stdio: ['ignore', 'pipe', 'pipe'],
  });
  let stderr = '';
  child.stderr!.setEncoding('utf8').on('data', (chunk: string) => (stderr += chunk));
  const ended = new Promise<string>((resolve) =>
    child.once('exit', (code, signal) => resolve(signal ?? `exit ${code}`)),
  );
  const stop = async () => {
    if (child.exitCode === null && child.signalCode === null) {
      child.kill('SIGTERM');
    }
    const timer = setTimeout(() => child.kill('SIGKILL'), stopTimeout);
    try {
      return await ended;
    } finally {
      clearTimeout(timer);
    }
  };
  try {
    const m = firstLinePattern.exec(await firstLine(child, startTimeout));
    if (m === null) {
      throw new Error('its first line is not the address as expected');
    }
    return { address: m[1], stop, stderr: () => stderr };
  } catch (err) {
    await stop();
    throw new Error(`agent-kourier ui did not start: ${scrub((err as Error).message)}; stderr: ${scrub(stderr)}`);
  }
}

// firstLine is the first line child prints on stdout, within ms.
function firstLine(child: ChildProcess, ms: number): Promise<string> {
  return new Promise((resolve, reject) => {
    const lines = createInterface({ input: child.stdout! });
    const done = (err: Error | null, line = '') => {
      clearTimeout(timer);
      child.off('exit', onExit);
      lines.close();
      child.stdout!.resume(); // nothing more is read: keep the pipe from filling
      if (err === null) {
        resolve(line);
      } else {
        reject(err);
      }
    };
    const onExit = (code: number | null, signal: string | null) =>
      done(new Error(`it ended (${signal ?? `exit ${code}`}) before it printed a line`));
    const timer = setTimeout(() => done(new Error(`it printed no line within ${ms} ms`)), ms);
    lines.once('line', (line) => done(null, line));
    child.once('exit', onExit);
  });
}

// openPage sends page to address from a script it runs in about:blank, not with page.goto: goto's errors and call log
// print the address, token and all, and evaluate's print no argument. It returns once the start screen is drawn: the
// page has read its token and had its first answer.
async function openPage(page: Page, address: string): Promise<void> {
  await page.evaluate((to) => {
    window.setTimeout(() => window.location.assign(to), 0);
  }, address);
  await expect(page.getByRole('heading', { level: 1, name: 'Start a set of files' })).toBeVisible();
}

// watch collects into problems what the page reports that it should not: a console error, an uncaught error and a
// Content-Security-Policy violation. The browser logs a console error for every answer of 4xx or 5xx, so a test that
// provokes a refusal on purpose (a 412 or 422 from the page's API) must allow that one error by name (allowRefusal).
async function watch(page: Page, problems: string[]): Promise<void> {
  page.on('console', (m) => {
    if (m.type() === 'error') {
      problems.push(scrub(`console: ${m.text()} (${m.location().url})`));
    }
  });
  page.on('pageerror', (err) => problems.push(scrub(`uncaught: ${err.message}`)));
  await page.exposeFunction('agentKourierTestViolation', (text: string) => problems.push(scrub(`policy: ${text}`)));
  await page.addInitScript(() => {
    document.addEventListener('securitypolicyviolation', (e) => {
      const w = window as unknown as { agentKourierTestViolation: (text: string) => void };
      w.agentKourierTestViolation(`${e.effectiveDirective} refused ${e.blockedURI || '(inline)'} at ${e.sourceFile}:${e.lineNumber}`);
    });
  });
}

// ui is set up for every test, whether it reads it or not: each test starts on the start screen of a server of its own,
// and ends with the checks on what the page reported and on how the server stopped.
const test = base.extend<{ ui: UI }>({
  ui: [
    async ({ page }, use) => {
      const parent = await mkdtemp(path.join(tmpdir(), 'agent-kourier-ui-test-'));
      const dir = path.join(parent, 'kourier');
      const problems: string[] = [];
      let reported: string[] = [];
      let server: Server | null = null;
      let ended = '';
      try {
        await watch(page, problems);
        server = await startServer(dir);
        await openPage(page, server.address);
        await use({ dir, problems });
      } finally {
        // What the page reports counts until the server begins to stop, and nothing after: the page is still open while the
        // server stops, and a request it makes then, as the check it makes after a save, is refused, which says nothing of
        // the page. A round trip to the page first brings in what it reported before (the browser's events come in order).
        await page.evaluate(() => undefined).catch(() => undefined);
        reported = [...problems];
        ended = server === null ? '' : await server.stop();
        await rm(parent, { recursive: true, force: true });
      }
      expect(reported, 'what the page reported').toEqual([]);
      expect(ended, `how agent-kourier ui ended after SIGTERM; stderr: ${scrub(server?.stderr() ?? '')}`).toBe('exit 0');
    },
    { auto: true },
  ],
});

// allowRefusal takes out of problems the one console error that the browser logs for an answer of status from path of the page's API,
// which the test provoked on purpose; it fails when there is not exactly one. The browser logs it a moment after the page has the
// answer, so it waits for the line.
async function allowRefusal(problems: string[], status: number, path: string): Promise<void> {
  const lines = () => problems.flatMap((p, i) => (p.startsWith('console: ') && p.includes(`status of ${status} `) && p.includes(`${path})`) ? [i] : []));
  await expect.poll(() => lines().length, { message: `the console errors of a ${status} from ${path}, in ${JSON.stringify(problems)}` }).toBe(1);
  problems.splice(lines()[0], 1);
}

// yamlOf is the YAML view of file: a text area named for it.
function yamlOf(page: Page, file: string) {
  return page.getByRole('textbox', { name: 'YAML of ' + file });
}

// headState is the header's text for a State, as exact text in the page's banner.
function headState(page: Page, text: string) {
  return page.getByRole('banner').getByText(text, { exact: true });
}

// objectView chooses the view of the open object of kind, a Binding or a webhook ChatConnection: its form, the view each opens in,
// or its YAML view. The page keeps the choice of each kind for the rest of the run.
async function objectView(page: Page, kind: 'Binding' | 'ChatConnection', view: 'Form' | 'YAML'): Promise<void> {
  const button = page.getByRole('group', { name: 'View of this ' + kind }).getByRole('button', { name: view, exact: true });
  await button.click();
  await expect(button).toHaveAttribute('aria-pressed', 'true');
}

// bindingView chooses the view of the open Binding (objectView).
async function bindingView(page: Page, view: 'Form' | 'YAML'): Promise<void> {
  await objectView(page, 'Binding', view);
}

// bindingForm is the form of the open Binding called name.
function bindingForm(page: Page, name: string) {
  return page.getByRole('region', { name: 'Binding ' + name });
}

// openRecipe chooses recipe on the start screen. A recipe's button is named by all the text of its card, so it is
// found by its data-key.
async function openRecipe(page: Page, recipe: string): Promise<void> {
  await page.locator(`[data-key="recipe:${recipe}"]`).click();
}

test('the page loads with no console error and no policy violation', async ({ page, ui }) => {
  await expect(page.locator('[data-key^="recipe:"]').first()).toBeVisible();
  expect(page.url().includes('#'), 'the address still has a fragment: the page left the token in it').toBe(false);
  await page.waitForLoadState('networkidle'); // the fonts and icons are asked for once the page draws text
  expect(ui.problems).toEqual([]);
});

test('the start screen opens the webhook-github recipe', async ({ page }) => {
  await openRecipe(page, 'webhook-github');
  await expect(page.getByRole('heading', { level: 1, name: 'Binding github-reviews' })).toBeVisible();
  await expect(page.locator('[data-key="form-view:form"]')).toHaveAttribute('aria-pressed', 'true'); // the form first
  await expect(bindingForm(page, 'github-reviews').getByRole('list', { name: 'Triggers' })).toBeVisible();
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  // The Triggers heading says once how triggers are numbered, as in the YAML's index and try, and that the first match wins.
  await expect(triggerControls(page, 'github-reviews').heading.locator('.form-heading-note')).toHaveText('numbered from 0, first match wins');
});

// The start screen says what each kind of object is, a sentence each under the picture, and what a trigger and an example event are
// before the first recipe.
test('the start screen says what each object is, and what a trigger and an example event are before the recipes', async ({ page }) => {
  const kinds = page.locator('.start-idea dl');
  await expect(kinds.locator('dt')).toHaveText(['ChatConnection', 'Binding', 'AgentBackend']);
  await expect(kinds.locator('dd')).toHaveText([/^Brings events in from Slack, Teams or one service's webhooks, such as GitHub's, and on Slack and Teams posts the agent's replies\.$/,
    /^Joins one channel of a connection to one agent: its triggers pick the events the agent is sent\.$/,
    /^Names the server your agents run on, by its URL, and how Agent Kourier talks to it: plain A2A \(the agent-to-agent protocol\) or kagent's flavour of it \(kagent, an agent platform for Kubernetes\)\.$/]);
  const words = page.getByText(/A trigger is a rule of a Binding .* An example event is an event built into the binary/);
  await expect(words).toBeVisible();
  expect(await words.evaluate((n) => Boolean(n.compareDocumentPosition(document.querySelector('[data-key^="recipe:"]')!) & Node.DOCUMENT_POSITION_FOLLOWING)),
    'the first recipe after the words').toBe(true);
});

test('an edit in the YAML view makes one example event miss, and the header says so', async ({ page }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  await bindingView(page, 'YAML'); // the case types in the Binding's YAML, which it shows only once chosen
  // The comment trigger takes action created, which the sample comment carries; asked for edited, it misses.
  const from = "action: '^created$'";
  const yaml = yamlOf(page, 'binding.yaml');
  const text = await yaml.inputValue();
  expect(text.split(from).length - 1, `how many times binding.yaml holds ${from}`).toBe(1);
  await yaml.fill(text.replace(from, () => "action: '^edited$'")); // a function: in a replacement string, $' is a pattern
  await expect(headState(page, '1 of 3 example events not as expected')).toBeVisible();
  await expect(headState(page, 'Not saved yet')).toBeVisible(); // a recipe no save has written: edited, it is still not saved yet
  await expect(page.locator('[data-key="event:github/issue_comment.mention"]')).toContainText('not as expected');
});

test("a save writes the files, and the files on disk are the page's text", async ({ page, ui }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  await expect(headState(page, 'Not saved yet')).toBeVisible(); // the directory does not exist yet
  // The page's text of each file: open each object, and read its file's YAML view, named "YAML of <file>". The Binding,
  // open now, and the webhook connection show it only once chosen; the choice holds for the run, so it is made once, here.
  await bindingView(page, 'YAML');
  await page.locator('[data-key="object:chatconnection.yaml#1"]').click();
  await objectView(page, 'ChatConnection', 'YAML');
  const texts = new Map<string, string>();
  for (const object of await page.getByRole('navigation', { name: 'Objects' }).locator('[data-key^="object:"]').all()) {
    await object.click();
    const yaml = page.getByRole('textbox', { name: /^YAML of / });
    const file = ((await yaml.getAttribute('aria-label')) ?? '').slice('YAML of '.length);
    texts.set(file, await yaml.inputValue());
  }
  // The route's last stop is the AgentBackend, which has no events: the ChatConnection is opened last, for its events below.
  await page.locator('[data-key="object:chatconnection.yaml#1"]').click();
  const names = [...texts.keys()].sort();
  expect(names).toEqual(['agentbackend.yaml', 'binding.yaml', 'chatconnection.yaml']);
  await page.locator('[data-key="save-open"]').click();
  const panel = page.getByRole('region', { name: 'Save to the directory' });
  await expect(panel).toBeVisible();
  const confirm = page.locator('[data-key="save-confirm"]');
  // Once the preview is in: one per file, all new, the recipe's kept example events among them.
  await expect(confirm).toHaveText('Save 7 files');
  await expect(panel.getByText('The files go to ' + ui.dir + '.', { exact: true })).toBeVisible();
  await confirm.click();
  // The header says how many files the save wrote, and opens on their names.
  const saved = headState(page, 'Saved 7 files');
  await expect(saved).toBeVisible();
  await expect(page.getByRole('region', { name: 'Save to the directory' })).toBeHidden();
  await saved.click();
  const written = [...names, ...githubExampleFiles];
  const savedNames = page.getByRole('banner').getByText(written.join(', ').replace(/, ([^,]*)$/, ' and $1') + '.', { exact: true });
  await expect(savedNames).toBeVisible();
  // A check draws the header anew: the mark keeps the focus, and stays open. The event is chosen from a script, which moves no focus,
  // and its report, which comes with the check, says the check has come: the ChatConnection, open last, shows what it read.
  const mark = page.locator('[data-key="saved"]');
  await expect(mark).toBeFocused();
  const other = page.locator('[data-key^="event:"]').nth(1);
  const otherName = ((await other.getAttribute('data-key')) ?? '').slice('event:'.length);
  await other.evaluate((node: HTMLElement) => node.click());
  await expect(page.getByRole('region', { name: 'Report of ' + otherName })
    .getByRole('heading', { name: 'Decode: what the connection read from the event' })).toBeVisible();
  await expect(mark).toBeFocused();
  await expect(savedNames).toBeVisible();
  expect((await readdir(ui.dir)).sort(), 'the files in the directory, and no temporary file').toEqual([...names, 'examples']);
  for (const [file, text] of texts) {
    expect(await readFile(path.join(ui.dir, file), 'utf8'), file).toBe(text);
  }
});

test('from an empty start, the add form adds a connection, a backend and a Binding', async ({ page }) => {
  await page.locator('[data-key="start-empty"]').click();
  const form = page.getByRole('form', { name: 'Add an object' });
  // Each add closes the form and opens the object it added; the toggle opens the form again.
  for (const offer of ['ChatConnection/webhook-github', 'AgentBackend/a2a', 'Binding/a2a']) {
    if (!(await form.isVisible())) {
      await page.locator('[data-key="add-toggle"]').click();
    }
    await form.locator('[data-key="add-offer"]').selectOption(offer);
    await form.locator('[data-key="add-submit"]').click();
    await expect(form).toBeHidden();
  }
  await expect(page.getByRole('heading', { level: 1, name: /^Binding / })).toBeVisible();
  await expect(page.getByRole('navigation', { name: 'Objects' }).locator('[data-key^="object:"]')).toHaveCount(3);
  await expect(headState(page, '1 warning, 2 values to fill')).toBeVisible();
  await expect(headState(page, 'Not saved yet')).toBeVisible();
});

// addThree starts empty and adds a webhook-github connection, an a2a backend and a Binding, as the add form starts them: the
// Binding is open, in its form.
async function addThree(page: Page): Promise<void> {
  await page.locator('[data-key="start-empty"]').click();
  const form = page.getByRole('form', { name: 'Add an object' });
  for (const offer of ['ChatConnection/webhook-github', 'AgentBackend/a2a', 'Binding/a2a']) {
    if (!(await form.isVisible())) {
      await page.locator('[data-key="add-toggle"]').click();
    }
    await form.locator('[data-key="add-offer"]').selectOption(offer);
    await form.locator('[data-key="add-submit"]').click();
    await expect(form).toBeHidden();
  }
  await expect(page.getByRole('heading', { level: 1, name: /^Binding / })).toBeVisible();
}

// gutterMark is the gutter's row of line n of the YAML view shown.
function gutterMark(page: Page, n: number) {
  return page.locator('.gutter-row').filter({ hasText: new RegExp(`^${n}$`) });
}

// lineIn is the number of the first line of text that holds s, from 1.
function lineIn(text: string, s: string): number {
  const i = text.split('\n').findIndex((line) => line.includes(s));
  expect(i, `a line that holds ${s}`).toBeGreaterThanOrEqual(0);
  return i + 1;
}

test("a half-built set says its warning in the warning colour and its values to fill apart, and shows each at its field and its line", async ({ page }) => {
  await addThree(page);
  const head = headState(page, '1 warning, 2 values to fill');
  await expect(head).toBeVisible();
  await expect(head).toHaveClass(/\bpill warn\b/);
  expect(await head.evaluate((n) => getComputedStyle(n).color), 'the warning colour, not the green of no problem')
    .not.toBe(await pillColour(page, 'ok'));
  await expect(page.getByRole('heading', { level: 2, name: '1 warning', exact: true })).toBeVisible();
  await expect(page.locator('[data-key^="warning:"]')).toHaveText([
    /spec\.chat\.triggers\[0\]\.match has no rule, so this webhookEvent trigger matches every event on the Binding's channel/]);
  await expect(page.locator('[data-key^="problem:"]')).toHaveCount(0);
  await expect(page.getByRole('heading', { level: 2, name: 'To fill before you deploy', exact: true })).toBeVisible();
  await expect(page.locator('[data-key^="fill:"]')).toHaveText([
    'To fill: AgentBackend agent: the agent\'s URL, now http://REPLACE-ME.agents.svc.cluster.local:8080',
    'To fill: Binding github: the channel, as its connection reads it from an event, now REPLACE-ME',
  ]);

  // In the form: under the channel, what it is to fill; under the trigger's empty Match, the warning, which the trigger's head counts.
  const form = bindingForm(page, 'github');
  await expect(form.getByRole('textbox', { name: 'Channel' })).toHaveAccessibleDescription(/^To fill: the channel, as its connection reads it from an event\. /);
  await expect(form.locator('.warn-note.fill-text')).toHaveCount(1);
  await expect(form.locator('.warn-note.warn-text').filter({ hasText: 'matches every event on the Binding' })).toBeVisible();
  await expect(form.locator('.trigger-head .pill.warn')).toHaveText('1 warning');
  await expect(form.locator('.trigger-head .pill.fill')).toHaveCount(0);
  // An empty Match says what it does, and the trigger says once what a pattern is.
  await expect(form.getByText('No rule, so every event matches.', { exact: true })).toBeVisible();
  await expect(form.getByText('Each pattern is a regular expression, which matches anywhere in the value: ^ anchors it to the start, and $ to the end.',
    { exact: true })).toHaveCount(1);

  // In the YAML view: the channel's line in the neutral tone, with what it is to fill, and the trigger's in the warning colour, each
  // with its band.
  await bindingView(page, 'YAML');
  const yaml = yamlOf(page, 'binding-github.yaml');
  const text = await yaml.inputValue();
  for (const [at, kind, title] of [
    ['    channel: REPLACE-ME', 'fill', 'To fill: the channel, as its connection reads it from an event'],
    ['- type: webhookEvent', 'warn', /^Warning: /],
  ] as const) {
    const n = lineIn(text, at);
    // The gutter draws the rows in sight: the line is scrolled to the top of the view.
    await yaml.evaluate((node, top) => { node.scrollTop = top; }, (n - 1) * 20);
    await expect(gutterMark(page, n), at).toHaveClass(new RegExp(`\\bmarked ${kind}\\b`));
    await expect(gutterMark(page, n), at).toHaveAttribute('title', title);
    await expect(page.locator('.bands .band.' + kind), at).toHaveCount(1);
  }

  // The objects: one with a warning has the warning's mark, which says how many and the values to fill; one with only values to fill
  // has the neutral mark, which says how many; the one with none has no mark.
  const objects = page.getByRole('navigation', { name: 'Objects' });
  const pillOf = (kind: string) => objects.locator('button.object').filter({ hasText: new RegExp('^' + kind + ' ') }).locator('.pill');
  await expect(pillOf('Binding')).toHaveAttribute('title', '1 warning, 1 value to fill');
  await expect(pillOf('Binding')).toHaveClass(/\bpill warn mark-only\b/);
  await expect(pillOf('AgentBackend')).toHaveAttribute('title', '1 value to fill');
  await expect(pillOf('AgentBackend')).toHaveClass(/\bpill fill mark-only\b/);
  await expect(pillOf('ChatConnection')).toHaveCount(0);
  expect((await stopsOf(page)).slice(1)).toEqual([
    expect.stringMatching(/^Open ChatConnection .*, no problem$/),
    expect.stringMatching(/^Open Binding .*, 1 warning, 1 value to fill$/),
    expect.stringMatching(/^Open AgentBackend .*, 1 value to fill$/),
  ]);

  // The list leads to the backend's url, at its line.
  await page.locator('[data-key="fill:0"]').click();
  await expect(page.getByRole('heading', { level: 1, name: 'AgentBackend agent' })).toBeVisible();
  const backend = await yamlOf(page, 'agentbackend-agent.yaml').inputValue();
  await expect(gutterMark(page, lineIn(backend, '  url: '))).toHaveClass(/\bmarked fill\b/);
  await expect(gutterMark(page, lineIn(backend, '  url: '))).toHaveAttribute('title', 'To fill: the agent\'s URL');
});

// pillColour is the colour of the text of a pill of tone in the header, drawn there for a moment.
async function pillColour(page: Page, tone: string): Promise<string> {
  return page.evaluate((t) => {
    const pill = document.createElement('span');
    pill.className = 'pill ' + t;
    document.getElementById('head-state')!.append(pill);
    const colour = getComputedStyle(pill).color;
    pill.remove();
    return colour;
  }, tone);
}

test('a recipe that works with values to fill says so in a neutral tone, lists them to fill, and is not saved yet until a save', async ({ page }) => {
  await openRecipe(page, 'custom-bot-trigger');
  const head = headState(page, 'Works with its example events · 3 values to fill');
  await expect(head).toBeVisible();
  await expect(head).toHaveClass(/\bpill fill\b/);
  // The header is drawn anew on every check: its colour is read once it is drawn.
  let colour = '';
  await expect.poll(async () => (colour = await head.evaluate((n) => getComputedStyle(n).color)), 'the header drawn').not.toBe('');
  expect(colour, 'the neutral tone').toBe(await pillColour(page, 'neutral'));
  expect(colour, 'not the warning colour').not.toBe(await pillColour(page, 'warn'));
  expect(colour, 'not the green of no problem').not.toBe(await pillColour(page, 'ok'));
  await expect(headState(page, 'Not saved yet')).toBeVisible();
  await expect(headState(page, 'Changed, not saved')).toHaveCount(0);

  // The list: no warning, and each value to fill, its object, what it is and the value it holds now, which leads to its control or
  // line.
  await expect(page.getByRole('heading', { level: 2, name: 'To fill before you deploy', exact: true })).toHaveClass(/\bfill-text\b/);
  await expect(page.getByRole('heading', { level: 2, name: /warning/ })).toHaveCount(0);
  await expect(page.locator('[data-key^="warning:"]')).toHaveCount(0);
  const fills = page.locator('[data-key^="fill:"]');
  await expect(fills).toHaveText([
    'To fill: AgentBackend ci-agents: the agent\'s URL, now http://REPLACE-ME.agents.svc.cluster.local:8080',
    'To fill: Binding ci-failures: the channel\'s ID, now CREPLACECI',
    'To fill: Binding ci-failures: the ID of the bot whose posts start a run, now B0REPLACEME',
  ]);
  await expect(fills.first()).toHaveClass(/\bproblem fill\b/);

  // In the form: the channel says what it is to fill, in the neutral tone, and the trigger whose bot is to fill says so on its head.
  const form = bindingForm(page, 'ci-failures');
  await expect(form.getByRole('textbox', { name: 'Channel' })).toHaveAccessibleDescription(/^To fill: the channel's ID\. /);
  await expect(form.locator('.fill-text').filter({ hasText: 'To fill: the channel\'s ID.' })).toBeVisible();
  await expect(form.locator('.warn-text')).toHaveCount(0);
  await expect(form.locator('.trigger-head .pill.fill')).toHaveText('to fill');
  await expect(form.locator('.trigger-head .pill.warn')).toHaveCount(0);

  // The route: the Binding and the backend have the neutral mark, which says how many, and no warning's mark.
  await expect(routeOf(page).locator('.pill.warn')).toHaveCount(0);
  await expect(routeOf(page).locator('.pill.fill.mark-only')).toHaveCount(2);
  expect((await stopsOf(page)).slice(1)).toEqual([
    expect.stringMatching(/^Open ChatConnection .*, no problem$/),
    expect.stringMatching(/^Open Binding .*, 2 values to fill$/),
    expect.stringMatching(/^Open AgentBackend .*, 1 value to fill$/),
  ]);

  // The bot's line leads to its trigger's control.
  await fills.nth(2).click();
  await expect(page.getByRole('heading', { level: 1, name: 'Binding ci-failures' })).toBeVisible();
  await expect(page.locator('[data-key="form:binding.yaml#1|sender|spec.chat.triggers[0].from.id"]')).toBeFocused();

  // Saved, the set is on disk: no "Not saved yet". An edit after it changes a set on disk.
  await page.locator('[data-key="save-open"]').click();
  await page.locator('[data-key="save-confirm"]').click();
  await expect(page.getByRole('banner').getByText(/^Saved \d+ files$/)).toBeVisible();
  await expect(headState(page, 'Not saved yet')).toHaveCount(0);
  await form.getByRole('textbox', { name: 'Channel' }).fill('C0123ABCD');
  await expect(headState(page, 'Works with its example events · 2 values to fill')).toBeVisible();
  await expect(headState(page, 'Changed, not saved')).toBeVisible();
  await expect(headState(page, 'Not saved yet')).toHaveCount(0);
});

// A value to fill is shown in the list by its first line, cut to 80 characters with an ellipsis, as try's text shows a value: a prompt
// left with its placeholder does not fill the list.
test('the list of values to fill shows the first line of a value, cut with an ellipsis', async ({ page }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  await bindingView(page, 'YAML');
  const yaml = yamlOf(page, 'binding.yaml');
  const text = await yaml.inputValue();
  const from = '          GitHub pull request #';
  expect(text.split(from).length - 1, `how many times binding.yaml holds ${from}`).toBe(1);
  await yaml.fill(text.replace(from, '          REPLACE-ME: say what to do.\n' + from));
  const fills = page.locator('[data-key^="fill:"]');
  await expect(fills).toHaveText(['To fill: Binding github-reviews: the prompt the agent gets, now REPLACE-ME: say what to do.…']);
  const long = 'REPLACE-ME: ' + 'x'.repeat(100);
  await yaml.fill(text.replace(from, '          ' + long + '\n' + from));
  await expect(fills).toHaveText(['To fill: Binding github-reviews: the prompt the agent gets, now ' + long.slice(0, 79) + '…']);
  // A first line of exactly 80 characters, with more after it, is cut too: the ellipsis counts among the 80.
  const eighty = 'REPLACE-ME: ' + 'y'.repeat(68);
  expect(eighty.length).toBe(80);
  await yaml.fill(text.replace(from, '          ' + eighty + '\n' + from));
  await expect(fills).toHaveText(['To fill: Binding github-reviews: the prompt the agent gets, now ' + eighty.slice(0, 79) + '…']);
});

// A line of the YAML view with a warning and a value to fill takes the warning's mark, and its title says both.
test('a YAML line with a warning and a value to fill is marked as a warning, and its title says both', async ({ page }) => {
  await addThree(page);
  await expect(headState(page, '1 warning, 2 values to fill')).toBeVisible();
  await bindingView(page, 'YAML');
  const yaml = yamlOf(page, 'binding-github.yaml');
  const text = await yaml.inputValue();
  const start = text.indexOf('      - type: webhookEvent\n');
  const end = text.indexOf('\n', text.indexOf('        limits: ', start)) + 1;
  expect(start, 'the trigger in the YAML').toBeGreaterThan(0);
  const line = "      - {type: webhookEvent, promptTemplate: 'REPLACE-ME: say what to do.', limits: {rateLimit: {maxRuns: 10, per: 1h, maxConcurrent: 1}, maxRunsPerDay: 40}}";
  await yaml.fill(text.slice(0, start) + line + '\n' + text.slice(end));
  await expect(headState(page, '1 warning, 3 values to fill')).toBeVisible();
  const n = lineIn(await yaml.inputValue(), line);
  await yaml.evaluate((node, top) => { node.scrollTop = top; }, (n - 1) * 20);
  await expect(gutterMark(page, n)).toHaveClass(/\bmarked warn\b/);
  await expect(gutterMark(page, n)).toHaveAttribute('title',
    /^Warning: has no rule, so this webhookEvent trigger matches every event on the Binding's channel\nTo fill: the prompt the agent gets$/);
});

// kindLines is, for each object's stop of the route, its kind and whether the kind is one line: as tall as its line box.
async function kindLines(page: Page): Promise<[string, boolean][]> {
  return routeOf(page).locator('button.object .object-kind').evaluateAll((kinds) => kinds.map((n) => {
    const line = parseFloat(getComputedStyle(n).lineHeight);
    return [n.textContent ?? '', n.getBoundingClientRect().height <= line + 0.5] as [string, boolean];
  }));
}

test("a stop's kind is one line beside a warning's mark, at every width the route is a row", async ({ page }) => {
  await addThree(page);
  await expect(headState(page, '1 warning, 2 values to fill')).toBeVisible();
  for (const width of [1100, 1280, 1439]) {
    await page.setViewportSize({ width, height: 900 });
    await expect(routeOf(page).locator('.pill.warn.mark-only'), `${width}px`).toHaveCount(1);
    await expect(routeOf(page).locator('.pill.fill.mark-only'), `${width}px`).toHaveCount(1);
    expect(await kindLines(page), `${width}px`).toEqual([['ChatConnection', true], ['Binding', true], ['AgentBackend', true]]);
  }
});

test("a stop's kind is one line beside the mark of its values to fill and what the stop did with the event, at every width the route is a row", async ({ page }) => {
  await openRecipe(page, 'custom-bot-trigger');
  await expect(headState(page, 'Works with its example events · 3 values to fill')).toBeVisible();
  await expect(routeOf(page)).toHaveAccessibleName('The way of ci/pipeline.failed');
  for (const width of [1100, 1280, 1439]) {
    await page.setViewportSize({ width, height: 900 });
    await expect(routeOf(page).locator('.pill.fill.mark-only'), `${width}px`).toHaveCount(2);
    expect(await kindLines(page), `${width}px`).toEqual([['ChatConnection', true], ['Binding', true], ['AgentBackend', true]]);
  }
});

// linearUnserved is a Binding the broker refuses, to add to the webhook-linear recipe's binding.yaml: its connection is missing.
const linearUnserved = `---
apiVersion: agentkourier.dev/v1alpha1
kind: Binding
metadata: {name: unserved, namespace: acme-webhooks}
spec:
  agent: {backendRef: {name: linear-agent}, name: planning-agent, namespace: agents}
  identity: {userId: agent-kourier-linear}
  chat:
    connectionRef: {name: missing}
    channel: ENG
    triggers:
      - type: webhookEvent
        match: {type: '^Issue$'}
        promptTemplate: An issue.
        limits: {rateLimit: {maxRuns: 1, per: 1h, maxConcurrent: 1}, maxRunsPerDay: 1}
`;

test('a miss, and then a problem, outrank a value to fill in the header, and the list still says it', async ({ page }) => {
  await openRecipe(page, 'webhook-linear');
  await expect(headState(page, 'Works with its example events · 1 value to fill')).toBeVisible();
  // The first trigger made to take no new issue: its event misses, and the header names the miss, not the value to fill.
  await page.locator('[data-key="form:binding.yaml#1|match|spec.chat.triggers[0].match.action"]').fill('^closed$');
  const miss = headState(page, '1 of 4 example events not as expected');
  await expect(miss).toBeVisible();
  await expect(miss).toHaveClass(/\bpill bad\b/);
  await expect(page.getByRole('heading', { level: 2, name: 'To fill before you deploy', exact: true })).toHaveClass(/\bfill-text\b/);
  // A Binding the broker refuses: the problem leads the header and the list, in the problem's colour, before the value to fill.
  await bindingView(page, 'YAML');
  const yaml = yamlOf(page, 'binding.yaml');
  await yaml.fill((await yaml.inputValue()) + linearUnserved);
  const both = headState(page, '1 problem, 1 of 4 example events not as expected');
  await expect(both).toBeVisible();
  await expect(both).toHaveClass(/\bpill bad\b/);
  await expect(page.getByRole('heading', { level: 2, name: '1 problem', exact: true })).toHaveClass(/\bbad-text\b/);
  await expect(page.locator('[data-key^="problem:"]')).toHaveCount(1);
  await expect(page.locator('[data-key^="warning:"]')).toHaveCount(0);
  await expect(page.locator('[data-key^="fill:"]')).toHaveText([/: the agent's URL, now http:\/\/REPLACE-ME\./]);
  expect(await page.locator('[data-key="problem:0"]').evaluate((n) => Boolean(n.compareDocumentPosition(document.querySelector('[data-key="fill:0"]')!)
    & Node.DOCUMENT_POSITION_FOLLOWING)), 'the value to fill after the problem').toBe(true);
});

test("an example event that did not run says it runs when chosen, and that it carries no expectation for this Binding", async ({ page }) => {
  await addThree(page);
  await expect(headState(page, '1 warning, 2 values to fill')).toBeVisible();
  const event = page.locator('[data-key="event:github/pull_request.opened"]');
  await expect(event.locator('.pill')).toHaveText('not run, runs when chosen');
  await expect(event.locator('.event-summary')).toHaveText(/ · no expectation for this Binding$/);
  await event.click();
  await expect(event.locator('.pill')).not.toHaveText(/not run/);
});

// The GitHub samples, in the order of the index, and what each event is, alone.
const githubEvents = ['github/pull_request.opened', 'github/pull_request.draft', 'github/issue_comment.mention'];
// githubExampleFiles are the files of the webhook-github recipe's example events, which the page keeps as the set's own, in the order a
// save names them.
const githubExampleFiles = ['examples/cases/github/issue_comment.mention.json', 'examples/cases/github/pull_request.draft.json',
  'examples/cases/github/pull_request.opened.json', 'examples/index.yaml'];
const githubWhat = ['a pull request opened', 'a draft pull request', 'a comment that mentions the agent'];

test("a Binding added to an empty set lists its connection's integration's example events first, each saying only what it is", async ({ page }) => {
  await page.locator('[data-key="start-empty"]').click();
  const form = page.getByRole('form', { name: 'Add an object' });
  for (const offer of ['ChatConnection/webhook-github', 'AgentBackend/a2a', 'Binding/a2a']) {
    if (!(await form.isVisible())) {
      await page.locator('[data-key="add-toggle"]').click();
    }
    await form.locator('[data-key="add-offer"]').selectOption(offer);
    await form.locator('[data-key="add-submit"]').click();
    await expect(form).toBeHidden();
  }
  await expect(page.getByRole('heading', { level: 1, name: /^Binding / })).toBeVisible();
  await expect(page.locator('.events button.event').first()).toBeVisible();
  expect(await eventLists(page)).toEqual({ first: githubEvents, others: [], othersOpen: 'false', shown: '', expectedWords: false });
  const toggle = page.locator('[data-key="toggle-others"]');
  await expect(toggle).toHaveText('Other example events (10)');
  await toggle.click();
  const lists = await eventLists(page);
  expect(lists.others, 'the others').toHaveLength(10);
  expect(lists.others.filter((n) => n.startsWith('github/')), 'the others of GitHub').toEqual([]);
  // No event says what a recipe's Binding does with it: this Binding is none of theirs.
  const summaries = await page.locator('.events .event-summary').allTextContents();
  expect(summaries).toHaveLength(13);
  githubWhat.forEach((what, i) => expect(summaries[i].startsWith(what), summaries[i]).toBe(true));
  for (const summary of summaries) {
    expect(summary).not.toMatch(/matches|turns away|starts a review/);
  }

  // The recipe's own Binding still says, of each of its events, what it does with it: they are its kept events now, in a kept
  // event's words.
  await goHome(page);
  await openRecipe(page, 'webhook-github');
  await question(page).getByRole('button', { name: 'Replace with webhook-github' }).click();
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  await expect(page.locator('.events .event-list:not(#other-events) .event-summary')).toHaveText([
    'a pull request opened, which trigger 0 matches · kept in examples/',
    'a draft pull request, which an exclude rule turns away · kept in examples/',
    'a comment that mentions the agent, which trigger 1 matches · kept in examples/',
  ]);
});

test("a Binding on a Jira connection added from its recipe lists Jira's example events first, though they mark no header", async ({ page }) => {
  await page.locator('[data-key="start-empty"]').click();
  const form = page.getByRole('form', { name: 'Add an object' });
  for (const offer of ['ChatConnection/webhook-jira', 'AgentBackend/a2a', 'Binding/a2a']) {
    if (!(await form.isVisible())) {
      await page.locator('[data-key="add-toggle"]').click();
    }
    await form.locator('[data-key="add-offer"]').selectOption(offer);
    await form.locator('[data-key="add-submit"]').click();
    await expect(form).toBeHidden();
  }
  await expect(page.getByRole('heading', { level: 1, name: /^Binding / })).toBeVisible();
  await expect(page.locator('.events button.event').first()).toBeVisible();
  expect(await eventLists(page)).toEqual({
    first: ['jira/issue_created', 'jira/issue_updated.summary', 'jira/issue_updated.other'], others: [], othersOpen: 'false', shown: '', expectedWords: false,
  });
  await expect(page.locator('[data-key="toggle-others"]')).toHaveText('Other example events (10)');
});

test('an edit in the form makes two events miss, a miss leads to its rule, and undoing it clears it', async ({ page }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  // The form is the Binding's view, and the YAML view is hidden while it is shown; the switch shows one and hides the other,
  // both ways.
  const yaml = yamlOf(page, 'binding.yaml');
  const channel = bindingForm(page, 'github-reviews').getByRole('textbox', { name: 'Channel', exact: true });
  await expect(yaml, 'the YAML view while the form is shown').toBeHidden();
  await expect(channel).toBeVisible();
  await bindingView(page, 'YAML');
  await expect(yaml).toBeVisible();
  await expect(channel, 'the form while the YAML view is shown').toBeHidden();
  await bindingView(page, 'Form');
  await expect(yaml, 'the YAML view once the form is shown again').toBeHidden();
  await expect(channel).toBeVisible();
  // The first trigger's action pattern. Every trigger's is named "Pattern of the rule on action", so it is found by its
  // data-key: the file and document of the Binding, the table, and the rule's path.
  const action = page.locator('[data-key="form:binding.yaml#1|match|spec.chat.triggers[0].match.action"]');
  const was = await action.inputValue();
  await action.fill('^closed$');
  await expect(headState(page, '2 of 3 example events not as expected')).toBeVisible();
  // The page shows the report of the first event not as expected, the opened pull request, on its own; the report names
  // the miss, and following it puts the focus on the rule that did not match the event.
  const report = page.getByRole('region', { name: 'Report of github/pull_request.opened' });
  await expect(report).toBeVisible();
  // Trigger 1, for comments, does not match it either: its miss is the second button.
  await report.getByRole('button', { name: /^trigger 0: match action .*Show in the form$/ }).click();
  await expect(action).toBeFocused();
  await action.fill(was);
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
});

// What the save warns of stops it only for a file changed on disk or a symbolic link: an example event not as expected does not.
test('the save says that only a file changed on disk or a symbolic link stops it', async ({ page, ui }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  await actionOf(page).fill('^closed$');
  await expect(headState(page, '2 of 3 example events not as expected')).toBeVisible();
  await page.locator('[data-key="save-open"]').click();
  const warnings = page.getByRole('region', { name: 'Save to the directory' }).getByRole('region', { name: 'Before you save' });
  await expect(warnings.getByText('These warnings do not stop the save, except one about a file changed on disk or a symbolic link: then a save writes nothing.', { exact: true })).toBeVisible();
  await expect(warnings.getByRole('listitem')).toHaveCount(2);
  await page.locator('[data-key="save-confirm"]').click();
  await expect(headState(page, 'Saved 7 files')).toBeVisible();
  expect((await readdir(ui.dir)).sort()).toEqual(['agentbackend.yaml', 'binding.yaml', 'chatconnection.yaml', 'examples']);
});

test('a save pressed at once after an edit in the form writes that edit', async ({ page, ui }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  await bindingForm(page, 'github-reviews').getByRole('textbox', { name: 'Channel', exact: true }).fill('acme/gadgets');
  await page.locator('[data-key="save-open"]').click(); // no wait: the save must send the form's edit first
  const confirm = page.locator('[data-key="save-confirm"]');
  await expect(confirm).toHaveText('Save 7 files');
  await confirm.click();
  await expect(headState(page, 'Saved 7 files')).toBeVisible();
  expect(await readFile(path.join(ui.dir, 'binding.yaml'), 'utf8')).toMatch(/^\s*channel: acme\/gadgets\b/m);
});

// actionOf is the pattern of trigger 0's match rule on action, in the form of the webhook-github recipe's Binding. Every
// trigger's is named "Pattern of the rule on action", so it is found by its data-key.
function actionOf(page: Page) {
  return page.locator('[data-key="form:binding.yaml#1|match|spec.chat.triggers[0].match.action"]');
}

// inWindow checks that each node is wholly in the window, with the page at its top.
async function inWindow(page: Page, nodes: [string, ReturnType<Page['locator']>][]): Promise<void> {
  expect(await page.evaluate(() => window.scrollY), 'the page scrolled').toBe(0);
  for (const [what, node] of nodes) {
    await expect(node, what).toBeInViewport({ ratio: 1 });
  }
}

test('as expected and after a miss, the result and every expected event are in one 1440x900 window', async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 900 });
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  const report = page.getByRole('region', { name: 'Report of github/pull_request.opened' });
  const events = page.locator('[data-key^="event:"]'); // the three that carry an expectation; the others are behind a disclosure
  await expect(events).toHaveCount(3);
  // The patterns have the room of the rule table: their column is at least twice as wide as the event's value.
  const [pattern, value] = await page.evaluate(() => {
    const table = document.querySelector('.trigger .rules')!;
    return ['th:nth-child(2)', 'th:nth-child(3)'].map((q) => table.querySelector(q)!.getBoundingClientRect().width);
  });
  expect(pattern, `the pattern column, against the value column of ${value}px`).toBeGreaterThanOrEqual(2 * value);
  const all = (first: [string, ReturnType<Page['locator']>][]) =>
    first.concat([['event 1', events.nth(0)], ['event 2', events.nth(1)], ['event 3', events.nth(2)]]);
  // As expected: the expectation held, then what took the event.
  await inWindow(page, all([
    ['the result', report.getByText(/^As your kept event expects: /)],
    ['the trigger that took it', report.getByText('trigger 0 (webhookEvent) matches it', { exact: true })],
  ]));
  await actionOf(page).fill('^closed$');
  await expect(headState(page, '2 of 3 example events not as expected')).toBeVisible();
  // After a miss: the report leads with its result and its cause; what the connection read is folded under them.
  await expect(report.getByRole('button', { name: /^What the connection read \(\d+ fields\)$/ })).toHaveAttribute('aria-expanded', 'false');
  await inWindow(page, all([
    ['the result', report.getByText('Not as your kept event expects:', { exact: true })],
    ['the cause', report.getByRole('button', { name: /^trigger 0: match action .*Show in the form$/ })],
  ]));
});

// unservedBinding is a second Binding for the end of webhook-github's binding.yaml, whole but for its connection, which the set
// does not have: the broker refuses it, a problem that leaves the set loading and the first Binding's events running.
const unservedBinding = `---
apiVersion: agentkourier.dev/v1alpha1
kind: Binding
metadata: {name: unserved, namespace: acme-webhooks}
spec:
  agent: {backendRef: {name: github-agent}, name: github-review-agent, namespace: github-agent}
  identity: {userId: agent-kourier-github}
  chat:
    connectionRef: {name: missing}
    channel: acme/gadgets
    triggers:
      - type: webhookEvent
        match: {event: '^push$'}
        promptTemplate: A push.
        limits: {rateLimit: {maxRuns: 1, per: 1h, maxConcurrent: 1}, maxRunsPerDay: 1}
`;

// headerHeights are the header's height at each of widths, the window resized to each in turn, 900px tall.
async function headerHeights(page: Page, widths: number[]): Promise<number[]> {
  const out: number[] = [];
  for (const width of widths) {
    await page.setViewportSize({ width, height: 900 });
    out.push(await page.locator('header.top').evaluate((node) => node.getBoundingClientRect().height));
  }
  return out;
}

test("the header is as tall in every state at a given width from 720px up, so that a check moves nothing under it", async ({ page }) => {
  // Under 900px the state has a row of its own, which the start screen, with no state, does not have.
  const widths = [1440, 1200, 1100, 900, 760, 720];
  const seen: [string, number[]][] = [];
  const note = async (state: string) => seen.push([state, await headerHeights(page, widths)]);
  await note('the start screen');
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  await expect(headState(page, 'Not saved yet')).toBeVisible();
  await note('no problem, not saved yet');
  const was = await actionOf(page).inputValue();
  await actionOf(page).fill('^closed$');
  await expect(headState(page, '2 of 3 example events not as expected')).toBeVisible();
  await note('2 of 3 not as expected, not saved yet');
  await actionOf(page).fill(was + '|REPLACE-ME');
  await expect(headState(page, 'Works with its example events · 1 value to fill')).toBeVisible();
  await note('a value to fill, not saved yet');
  await actionOf(page).fill(was);
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  await page.locator('[data-key="save-open"]').click();
  await expect(page.locator('[data-key="save-confirm"]')).toHaveText('Save 7 files');
  await page.locator('[data-key="save-confirm"]').click();
  await expect(headState(page, 'Saved 7 files')).toBeVisible();
  await expect(page.getByRole('banner').locator('details.saved')).not.toHaveAttribute('open');
  await note('no problem, saved with its names closed');
  await actionOf(page).fill('^closed$');
  await expect(headState(page, '2 of 3 example events not as expected')).toBeVisible();
  await expect(headState(page, 'Changed, not saved')).toBeVisible();
  await note('2 of 3 not as expected, changed since the save');
  await bindingView(page, 'YAML');
  const yaml = yamlOf(page, 'binding.yaml');
  await yaml.fill((await yaml.inputValue()) + unservedBinding);
  await expect(headState(page, '1 problem, 2 of 3 example events not as expected')).toBeVisible();
  await note('a problem and 2 of 3 not as expected, the longest verdict');
  await yaml.fill((await yaml.inputValue()) + 'spec: [\n');
  await expect(headState(page, 'No result: 1 problem stops the files loading')).toBeVisible();
  await note('a problem that stops the files loading');
  widths.forEach((width, i) => {
    const states = width < 900 ? seen.filter(([state]) => state !== 'the start screen') : seen;
    const heights = states.map(([state, h]) => `${state}: ${h[i]}`);
    expect(new Set(states.map(([, h]) => h[i])).size, `the header's height at ${width}px, by state: ${heights.join('; ')}`).toBe(1);
  });
});

// The names of the last save open in the window at every width, under a short verdict and under a long one.
for (const miss of [false, true]) {
  test(`the names of the last save open in the window, ${miss ? 'under a verdict of a miss' : 'with no problem'}`, async ({ page }) => {
    await openRecipe(page, 'webhook-github');
    await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
    const verdict = miss ? '2 of 3 example events not as expected' : 'No problem, 3 example events as expected';
    if (miss) {
      await actionOf(page).fill('^closed$');
      await expect(headState(page, verdict)).toBeVisible();
    }
    await page.locator('[data-key="save-open"]').click();
    await expect(page.locator('[data-key="save-confirm"]')).toHaveText('Save 7 files');
    await page.locator('[data-key="save-confirm"]').click();
    await expect(headState(page, 'Saved 7 files')).toBeVisible();
    await expect(headState(page, verdict)).toBeVisible();
    await headState(page, 'Saved 7 files').click();
    const names = page.getByRole('banner').locator('.saved-names');
    await expect(names).toBeVisible();
    for (const width of [420, 560, 760, 900, 1100, 1440]) {
      await page.setViewportSize({ width, height: 900 });
      const [scroll, inner, left, right] = await names.evaluate((node) => {
        const box = node.getBoundingClientRect();
        return [document.documentElement.scrollWidth, window.innerWidth, box.left, box.right];
      });
      expect(scroll, `the page's width at ${width}px, the names open`).toBe(inner);
      expect(left >= 0 && right <= inner, `the names at ${width}px, from ${left} to ${right}`).toBe(true);
    }
  });
}

test('every recipe of the start screen is in one 1440x900 window', async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 900 });
  const recipes = page.locator('[data-key^="recipe:"]');
  expect(await recipes.count(), 'the recipes').toBeGreaterThan(6);
  await inWindow(page, (await recipes.all()).map((node, i) => [`recipe ${i + 1}`, node] as [string, ReturnType<Page['locator']>]));
});

// The screen of a set with no file keeps the start screen's panel, with the add form in the recipes' place: no objects row, editor or
// events pane, and one "Add an object" at most, the button that stands in the form's place while it is closed.
test('an empty set has the add form beside the panel, and the focus goes where the person goes', async ({ page }) => {
  await page.locator('[data-key="start-empty"]').click();
  const form = page.getByRole('form', { name: 'Add an object' });
  const toggle = page.getByRole('button', { name: 'Add an object' });
  await expect(form).toBeVisible();
  await expect(page.locator('[data-key="add-offer"]')).toBeFocused();
  await expect(page.getByRole('heading', { level: 1, name: 'No file yet' })).toBeVisible();
  await expect(toggle).toHaveCount(0);
  await expect(page.getByRole('navigation', { name: 'Objects' })).toHaveCount(0);
  await expect(page.locator('main.editor, .events-wrap')).toHaveCount(0);
  await expect(page.getByText('No object yet.', { exact: true })).toHaveCount(0);
  await form.locator('[data-key="add-cancel"]').click();
  await expect(form).toBeHidden();
  await expect(toggle).toHaveCount(1);
  await expect(toggle).toBeFocused();
  await toggle.click();
  await expect(form).toBeVisible();
  await expect(toggle).toHaveCount(0);
  await expect(page.locator('[data-key="add-offer"]')).toBeFocused();
  await page.locator('[data-key="start-from-recipe"]').click();
  await expect(page.locator('[data-key^="recipe:"]').first()).toBeFocused();
});

test('in an empty set, a name the server refuses keeps the form open, with the focus on the name', async ({ page, ui }) => {
  await page.locator('[data-key="start-empty"]').click();
  const form = page.getByRole('form', { name: 'Add an object' });
  const name = form.locator('[data-key="add-input:name"]');
  await name.fill('Not A Name');
  await form.locator('[data-key="add-submit"]').click();
  await expect(form.getByRole('alert')).toContainText('Not added');
  await expect(form).toBeVisible();
  await expect(name).toBeFocused();
  // The message is under the name, which is marked invalid and names it.
  await expect(name).toHaveAttribute('aria-invalid', 'true');
  await expect(name).toHaveAttribute('aria-errormessage', 'add-error');
  expect(await name.evaluate((node) => node.nextElementSibling?.id), 'what follows the name').toBe('add-error');
  // Still the screen of an empty set: the panel's way back, and no editor.
  await expect(page.locator('[data-key="start-from-recipe"]')).toBeVisible();
  await expect(page.locator('main.editor')).toHaveCount(0);
  await allowRefusal(ui.problems, 422, '/api/change');
});

// discIcon is the shape of the icon a disc or a tab draws: the path of its SVG.
async function discIcon(node: ReturnType<Page['locator']>): Promise<string> {
  return (await node.locator('svg path').getAttribute('d')) ?? '';
}

// Each event's disc draws its connection's platform, which the State gives: the same icon as the recipe's card and the connection's
// stop on the route, both drawn from it, and another for a set on another platform.
for (const [recipe, other] of [['webhook-github', 'custom-bot-trigger'], ['custom-bot-trigger', 'webhook-github']]) {
  test(`each event of ${recipe} has the disc of its connection's platform`, async ({ page }) => {
    const card = await discIcon(page.locator(`[data-key="recipe:${recipe}"] .disc`));
    expect(card, 'the icon of a webhook set and of a Slack set').not.toBe(await discIcon(page.locator(`[data-key="recipe:${other}"] .disc`)));
    await openRecipe(page, recipe);
    await expect(page.getByRole('banner').getByText(/^(?:Works with its example events · \d values? to fill|No problem, \d example events as expected)$/)).toBeVisible();
    const stop = page.getByRole('navigation', { name: 'Objects' }).locator('[data-key^="object:"]').filter({ hasText: 'ChatConnection' });
    expect(await discIcon(stop.locator('.object-icon')), "the connection's stop").toBe(card);
    const events = page.locator('[data-key^="event:"]');
    expect(await events.count(), 'the events').toBeGreaterThan(1);
    for (const event of await events.all()) {
      expect(await discIcon(event.locator('.disc')), `the disc of ${await event.getAttribute('data-key')}`).toBe(card);
    }
  });
}

// While the files do not load, the State has no platform for a Binding: each event's disc is the plain one of the pane, whatever
// the event's name says.
test("while the files do not load, each event's disc is the plain one", async ({ page }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  await bindingView(page, 'YAML');
  const yaml = yamlOf(page, 'binding.yaml');
  await yaml.fill((await yaml.inputValue()) + 'spec: [\n');
  await expect(headState(page, 'No result: 1 problem stops the files loading')).toBeVisible();
  const plain = await discIcon(page.locator('#events-title'));
  const events = page.locator('[data-key^="event:"]');
  expect(await events.count(), 'the events').toBeGreaterThan(1);
  for (const event of await events.all()) {
    const key = (await event.getAttribute('data-key')) ?? '';
    expect(key.startsWith('event:github/'), key).toBe(true);
    expect(await discIcon(event.locator('.disc')), `the disc of ${key}`).toBe(plain);
  }
});

test("the mark that a trigger did not match the event moves no rule under the trigger's heading", async ({ page }) => {
  const widths = [1440, 1200, 1100, 900];
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  const headKey = 'form:binding.yaml#1|trigger|spec.chat.triggers[0]';
  const head = page.locator(`[data-key="${headKey}"]`);
  // Where the first rule is under the heading, at each width. The heading and the rule are found and measured in one step, so that
  // both are of the same drawing: a node held from an earlier one is out of the page, and its top reads 0.
  const places = async () => {
    const out: number[] = [];
    for (const width of widths) {
      await page.setViewportSize({ width, height: 900 });
      const place = await page.evaluate(([h, r]) => {
        const heading = document.querySelector(`[data-key="${h}"]`);
        const row = document.querySelector(`[data-key="${r}"]`)?.closest('tr') ?? null;
        if (heading === null || row === null) {
          return `missing: ${heading === null ? 'the trigger\'s heading' : ''}${heading === null && row === null ? ' and ' : ''}${row === null ? 'the row of its first rule' : ''}`;
        }
        return row.getBoundingClientRect().top - heading.getBoundingClientRect().top;
      }, [headKey, 'form:binding.yaml#1|match|spec.chat.triggers[0].match.event']);
      if (typeof place === 'string') {
        throw new Error(`at ${width}px, ${place}`);
      }
      out.push(place);
    }
    return out;
  };
  await expect(head.locator('.pill')).toHaveCount(0);
  const before = await places();
  await actionOf(page).fill('^closed$');
  await expect(headState(page, '2 of 3 example events not as expected')).toBeVisible();
  await expect(head.getByText('did not match the event', { exact: true })).toBeVisible();
  expect(await places(), `the first rule's place under the heading at ${widths.join(', ')}px`).toEqual(before);
  // The mark under the event's value is one line wherever the table has columns, and so makes its row no taller.
  const mark = page.locator('.rule-value .miss-mark');
  for (const width of [1440, 1200, 1100]) {
    await page.setViewportSize({ width, height: 900 });
    const lines = await mark.evaluate((node) => {
      const text = [...node.childNodes].find((c) => c.nodeType === Node.TEXT_NODE)!;
      const range = document.createRange();
      range.selectNodeContents(text);
      return new Set([...range.getClientRects()].map((r) => Math.round(r.top))).size;
    });
    expect(lines, `the lines of "Did not match" at ${width}px`).toBe(1);
  }
});

test('every control the keyboard reaches in the form shows its whole focus ring', async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 900 });
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  const channel = bindingForm(page, 'github-reviews').getByRole('textbox', { name: 'Channel', exact: true });
  await channel.focus();
  // Tab from the first field to the last control of the editor. Each control's ring, its outline and the space before it, is in the
  // window and in every box that clips what it holds: the editor, which scrolls, and a table's scroll box.
  const seen: string[] = [];
  for (let i = 0; i < 200; i++) {
    const ring = await page.evaluate(() => {
      const node = document.activeElement as HTMLElement | null;
      if (node === null || node.closest('.editor') === null) {
        return null;
      }
      const s = getComputedStyle(node);
      const out = s.outlineStyle === 'none' ? 0 : parseFloat(s.outlineWidth) + parseFloat(s.outlineOffset);
      const r = node.getBoundingClientRect();
      const box = { top: r.top - out, bottom: r.bottom + out, left: r.left - out, right: r.right + out };
      const cut: string[] = [];
      if (box.top < 0 || box.bottom > window.innerHeight) {
        cut.push('the window');
      }
      for (let up = node.parentElement; up !== null && up !== document.body; up = up.parentElement) {
        const u = getComputedStyle(up);
        if (u.overflowX === 'visible' && u.overflowY === 'visible') {
          continue;
        }
        const c = up.getBoundingClientRect();
        const inner = { top: c.top + up.clientTop, left: c.left + up.clientLeft, bottom: c.top + up.clientTop + up.clientHeight, right: c.left + up.clientLeft + up.clientWidth };
        if (box.top < inner.top - 0.5 || box.bottom > inner.bottom + 0.5 || box.left < inner.left - 0.5 || box.right > inner.right + 0.5) {
          cut.push(up.className || up.tagName);
        }
      }
      return { key: node.dataset.key ?? node.tagName, style: s.outlineStyle, cut };
    });
    if (ring === null) {
      break;
    }
    seen.push(ring.key);
    expect(ring.style, `the focus ring of ${ring.key}`).not.toBe('none');
    expect(ring.cut, `what cuts the focus ring of ${ring.key}`).toEqual([]);
    await page.keyboard.press('Tab');
  }
  expect(seen.some((k) => k.includes(':insert:')), 'the tab order reached the template\'s chips').toBe(true);
});

test("an add row's button is as tall as the fields beside it", async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 900 });
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  const rows = bindingForm(page, 'github-reviews').locator('.add-row');
  expect(await rows.count(), 'the add rows of the form').toBeGreaterThan(1);
  for (const row of await rows.all()) {
    const heights = await row.evaluate((node) => ({
      label: node.querySelector('.button')!.textContent ?? '',
      button: node.querySelector('.button')!.getBoundingClientRect().height,
      fields: [...node.querySelectorAll('.form-input')].map((f) => f.getBoundingClientRect().height),
    }));
    expect(heights.fields.length, `the fields beside "${heights.label}"`).toBeGreaterThan(0);
    for (const h of heights.fields) {
      expect(heights.button, `"${heights.label}" beside a field ${h}px tall`).toBe(h);
    }
  }
});

// triggerControls is the open Binding form's Triggers heading, the group that adds a trigger, its button, and the triggers.
function triggerControls(page: Page, binding: string) {
  const form = bindingForm(page, binding);
  const add = form.getByRole('group', { name: 'Add a trigger' });
  return {
    heading: form.getByRole('heading', { level: 2, name: /^Triggers/ }),
    add,
    button: add.getByRole('button', { name: 'Add a trigger', exact: true }),
    heads: form.locator('.trigger-head'),
  };
}

// box is the bounding box of l, which must be drawn.
async function box(l: Locator) {
  const b = await l.boundingBox();
  expect(b, 'a box drawn').not.toBeNull();
  return b!;
}

test('Add a trigger stands beside the Triggers heading, in view at 1440x900 with both triggers open, and adds a trigger', async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 900 });
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  const c = triggerControls(page, 'github-reviews');
  await expect(c.heads).toHaveCount(2);
  await expect(c.heads.nth(0)).toHaveAttribute('aria-expanded', 'true');
  await c.heads.nth(1).click(); // the click scrolls to the second trigger's head
  await expect(c.heads.nth(1)).toHaveAttribute('aria-expanded', 'true');
  // At the top of the page and of the editor, which scrolls, it is whole in the window and in the editor.
  await page.evaluate(() => {
    window.scrollTo(0, 0);
    document.querySelector('.editor')!.scrollTop = 0;
  });
  await expect(c.button).toBeInViewport({ ratio: 1 });
  await expect(c.add.getByRole('combobox', { name: 'Type of a new trigger' })).toBeInViewport({ ratio: 1 });
  // Beside the heading: on its line, above the first trigger.
  const heading = await box(c.heading);
  const button = await box(c.button);
  expect(button.y < heading.y + heading.height && heading.y < button.y + button.height, 'the button on the heading\'s line').toBe(true);
  expect(button.x, 'the button after the heading').toBeGreaterThan(heading.x);
  expect(button.y + button.height, 'the button above the first trigger').toBeLessThanOrEqual((await box(c.heads.nth(0))).y);
  await c.button.click();
  await expect(c.heads).toHaveCount(3);
  await expect(c.heads.nth(2)).toBeFocused();
  await expect(c.heads.nth(2)).toHaveAttribute('aria-expanded', 'true');
});

// A trigger added on a webhook connection loads: the server starts it with a prompt to fill and the last trigger's limits, so the
// header names no problem, and the trigger shows its value to fill under its prompt and its warning under its empty Match.
test('a trigger added on a webhook connection loads, with a prompt to fill and the last trigger\'s limits', async ({ page }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  const form = bindingForm(page, 'github-reviews');
  const c = triggerControls(page, 'github-reviews');
  await c.button.click();
  await expect(c.heads).toHaveCount(3);
  await expect(c.heads.nth(2)).toHaveAttribute('aria-expanded', 'true');
  await expect(page.getByRole('banner')).not.toContainText('problem stops');
  await expect(page.getByRole('banner')).not.toContainText(/\d+ problems?\b/);
  await expect(page.locator('[data-key^="problem:"]')).toHaveCount(0);
  await expect(form.locator('.problem-note')).toHaveCount(0);
  const t = 'spec.chat.triggers[2]';
  await expect(form.locator(`[data-key="form:binding.yaml#1|template|${t}.promptTemplate"]`)).toHaveValue('REPLACE-ME: say what the agent should do with this event.');
  await expect(form.locator(`[data-key="form:binding.yaml#1|max-runs|${t}.limits.rateLimit.maxRuns"]`)).toHaveValue('20');
  await expect(form.locator(`[data-key="form:binding.yaml#1|max-day|${t}.limits.maxRunsPerDay"]`)).toHaveValue('60');
  await expect(form.locator('li.trigger').nth(2).locator('.warn-note')).toHaveCount(2);
  await expect(form.locator('li.trigger').nth(2).locator('.warn-note.fill-text')).toHaveText('To fill: the prompt the agent gets.');
  await expect(c.heads.nth(2).locator('.pill')).toHaveText(['1 warning', 'to fill']);
  await expect(page.locator('[data-key^="warning:"]')).toHaveCount(1);
  await expect(page.locator('[data-key^="fill:"]')).toHaveText(
    ['To fill: Binding github-reviews: the prompt the agent gets, now REPLACE-ME: say what the agent should do with this event.']);
});

// A trigger with no rule takes every event a second one of its type would, so the broker refuses the second as a duplicate: once
// one is added, Add a trigger says why it adds no other and leads to that trigger, and once it has a rule the add is offered again.
test('Add a trigger adds no second trigger with no rule, says why, and is offered again once the first has one', async ({ page }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  const form = bindingForm(page, 'github-reviews');
  const c = triggerControls(page, 'github-reviews');
  await c.button.click();
  await expect(c.heads).toHaveCount(3);
  await expect(c.button).toBeDisabled();
  const type = c.add.getByRole('combobox', { name: 'Type of a new trigger' });
  await expect(type).toBeDisabled();
  await expect(type.locator('option')).toHaveText(['webhookEvent (trigger 2 of this type has no rule)']);
  const why = c.add.locator('.add-blocked');
  await expect(why).toContainText('No trigger can be added: trigger 2, a webhookEvent trigger, has no rule, so a new one would never run. Give trigger 2 a rule first.');
  await expect(c.button).toHaveAttribute('aria-describedby', (await why.getAttribute('id'))!);
  // It leads to the trigger, open, with the focus on its heading.
  await c.heads.nth(2).click();
  await expect(c.heads.nth(2)).toHaveAttribute('aria-expanded', 'false');
  await why.getByRole('button', { name: 'Open trigger 2', exact: true }).click();
  await expect(c.heads.nth(2)).toHaveAttribute('aria-expanded', 'true');
  await expect(c.heads.nth(2)).toBeFocused();
  // Given a rule, the trigger is no longer what a new one would be, and the add is offered again.
  const row = form.locator('.trigger').nth(2).getByRole('group', { name: 'Add a rule to match' });
  await row.getByLabel('Field').selectOption('event');
  await row.getByLabel('Pattern').fill('^release$');
  await row.getByRole('button', { name: 'Add the rule', exact: true }).click();
  await expect(c.button).toBeEnabled();
  await expect(type.locator('option')).toHaveText(['webhookEvent']);
  await expect(why).toHaveCount(0);
});

// On Slack, with a mention trigger, a personMessage trigger with no rule and a botMessage trigger with no sender and no rule, no type
// is offered: the row names each type's trigger, and leads to the first that an edit can change, not the mention trigger.
test('on Slack, with every type taken, Add a trigger names each and leads to the first trigger an edit can change', async ({ page }) => {
  await openRecipe(page, 'prompt-agent');
  const c = triggerControls(page, 'prompt-chat');
  const type = c.add.getByRole('combobox', { name: 'Type of a new trigger' });
  await type.selectOption('personMessage');
  await c.button.click();
  await expect(c.heads).toHaveCount(2);
  await expect(type).toHaveValue('botMessage'); // the only type left that is offered
  await c.button.click();
  await expect(c.heads).toHaveCount(3);
  await expect(c.button).toBeDisabled();
  await expect(type.locator('option')).toHaveText(['mention (trigger 0 is a mention trigger already)',
    'botMessage (trigger 2 of this type has no sender and no rule)', 'personMessage (trigger 1 of this type has no rule)']);
  const why = c.add.locator('.add-blocked');
  await expect(why).toContainText('No trigger can be added: trigger 0 is a mention trigger already; trigger 2, a botMessage trigger, has no' +
    ' sender and no rule; trigger 1, a personMessage trigger, has no rule, so a new one would never run. Give trigger 2 a sender or a rule' +
    ' first.');
  await c.heads.nth(2).click();
  await expect(c.heads.nth(2)).toHaveAttribute('aria-expanded', 'false');
  await why.getByRole('button', { name: 'Open trigger 2', exact: true }).click();
  await expect(c.heads.nth(2)).toHaveAttribute('aria-expanded', 'true');
  await expect(c.heads.nth(2)).toBeFocused();
});

// On Slack, a botMessage trigger added starts with a prompt to fill and limits, and needs its sender: "required" shows under the
// Sender ID until a bot ID is filled in, and then the files load.
test('on Slack, a botMessage trigger added needs its sender ID, and loads once it has one', async ({ page }) => {
  await openRecipe(page, 'prompt-agent');
  const form = bindingForm(page, 'prompt-chat');
  const c = triggerControls(page, 'prompt-chat');
  await expect(c.heads).toHaveCount(1);
  // The Binding's mention trigger is the one a Binding takes, so mention is not offered, and the first type that is, is chosen.
  const type = c.add.getByRole('combobox', { name: 'Type of a new trigger' });
  await expect(type.locator('option[value="mention"]')).toBeDisabled();
  await expect(type.locator('option[value="mention"]')).toHaveText('mention (trigger 0 is a mention trigger already)');
  await expect(type).toHaveValue('botMessage');
  await type.selectOption('botMessage');
  await c.button.click();
  await expect(c.heads).toHaveCount(2);
  await expect(headState(page, 'No result: 1 problem stops the files loading')).toBeVisible();
  const sender = form.locator('[data-key="form:binding.yaml#1|sender|spec.chat.triggers[1].from.id"]');
  await expect(sender).toBeVisible();
  const note = form.locator('.problem-note');
  await expect(note).toHaveCount(1);
  await expect(note).toContainText('required');
  expect(await sender.evaluate((n) => n.nextElementSibling !== null && n.nextElementSibling.classList.contains('problem-note'))).toBe(true);
  await sender.fill('B0123ABCD');
  await expect(page.getByRole('banner')).not.toContainText('problem');
  await expect(note).toHaveCount(0);
});

// On Slack, a mention trigger added is its type alone, as a mention takes no prompt and no limits, and loads.
test('on Slack, a mention trigger added loads', async ({ page }) => {
  await openRecipe(page, 'custom-bot-trigger');
  const bot = triggerControls(page, 'ci-failures');
  await expect(bot.heads).toHaveCount(1);
  await bot.add.getByRole('combobox', { name: 'Type of a new trigger' }).selectOption('mention');
  await bot.button.click();
  await expect(bot.heads).toHaveCount(2);
  await expect(page.locator('[data-key^="problem:"]')).toHaveCount(0);
  await expect(page.getByRole('banner')).not.toContainText(/\d+ problems?\b|problem stops/);
});

test('on a phone, Add a trigger is under the Triggers heading, above the first trigger, whole in the form', async ({ page }) => {
  await page.setViewportSize({ width: 420, height: 900 });
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  const c = triggerControls(page, 'github-reviews');
  // The form is drawn again when the check of the event shown comes in: scroll until the heading drawn last is in view.
  await expect(async () => {
    await c.heading.scrollIntoViewIfNeeded({ timeout: 1000 });
    await expect(c.button).toBeInViewport({ ratio: 1, timeout: 1000 });
  }).toPass();
  const heading = await box(c.heading);
  const button = await box(c.button);
  const form = await box(bindingForm(page, 'github-reviews'));
  expect(button.y, 'the button at or under the heading').toBeGreaterThanOrEqual(heading.y);
  expect(button.y + button.height, 'the button above the first trigger').toBeLessThanOrEqual((await box(c.heads.nth(0))).y);
  expect(button.x + button.width, 'the button inside the form').toBeLessThanOrEqual(form.x + form.width);
});

test('the row that adds a rule reads as a row to fill: its pattern box says a pattern', async ({ page }) => {
  await addThree(page);
  const row = bindingForm(page, 'github').getByRole('group', { name: 'Add a rule to match' });
  const pattern = row.getByRole('textbox', { name: 'Pattern', exact: true });
  await expect(pattern).toHaveValue('');
  await expect(pattern).toHaveAttribute('placeholder', 'a pattern');
  await expect(row.getByText('New rule', { exact: true })).toBeVisible();
});

// Under a table of rules, the row that adds one is not drawn as one more rule: it says New rule, it has a dashed border, and no
// value of the event. Its colours are tokens whose contrast assets_test.go checks.
test('under its rules, the row that adds a rule says New rule and is dashed, not drawn as a rule', async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 900 });
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  const form = bindingForm(page, 'github-reviews');
  for (const which of ['match', 'exclude']) {
    const row = form.getByRole('group', { name: 'Add a rule to ' + which }).first();
    await expect(row.getByText('New rule', { exact: true }), `the ${which} row's label`).toBeVisible();
    await expect(row.getByRole('button', { name: 'Add the rule', exact: true })).toBeVisible();
    await expect(row.getByRole('textbox', { name: 'Pattern', exact: true })).toHaveAttribute('placeholder', 'a pattern');
    // Retrying assertions: the form is drawn again when the State for the event shown comes in; a row found before that is
    // detached, and its computed style is empty.
    await expect(row, `the ${which} row's border`).toHaveCSS('border-top-style', 'dashed');
    await expect(row, `the ${which} row's border`).toHaveCSS('border-top-width', '1px');
    await expect(row.locator('.rule-value'), `the ${which} row's value column`).toHaveCount(0);
  }
});

// connectionForm is the form of the fields of the open ChatConnection called name.
function connectionForm(page: Page, name: string) {
  return page.getByRole('region', { name: 'ChatConnection ' + name });
}

// fieldValue is what the connection's form says the field name read from the event shown.
function fieldValue(form: Locator, name: string) {
  return form.getByRole('row').filter({ has: form.page().getByRole('textbox', { name: 'Name of the field ' + name, exact: true }) })
    .locator('.rule-value');
}

// A rule's field list ends with Add a field to the connection…: the connection's form opens with a new field's Name in focus. The
// field added there is written after the others in their style, shows the value it reads from an event of the person's own, and is
// offered first by the rule once the form leads back to the Binding.
test("a rule's field list adds a field to the webhook connection, which the rule then offers", async ({ page }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  const addRow = bindingForm(page, 'github-reviews').getByRole('group', { name: 'Add a rule to match' }).first();
  // The way to the connection is a button: the Field list holds fields only, so that moving through it opens nothing.
  await expect(addRow.getByLabel('Field', { exact: true }).locator('option', { hasText: 'connection' })).toHaveCount(0);
  await addRow.getByRole('button', { name: 'Add a field to the connection…', exact: true }).click();
  await expect(page.getByRole('heading', { level: 1, name: 'ChatConnection github' })).toBeVisible();
  const form = connectionForm(page, 'github');
  const add = form.getByRole('group', { name: 'Add a field' });
  await expect(add.getByRole('textbox', { name: 'Name', exact: true })).toBeFocused();
  await add.getByRole('textbox', { name: 'Name', exact: true }).fill('release');
  await add.getByRole('textbox', { name: 'JSON Pointer', exact: true }).fill('/release/tag_name');
  await add.getByRole('combobox', { name: 'Kind', exact: true }).selectOption('id');
  await add.getByRole('button', { name: 'Add the field', exact: true }).click();
  await expect(form.getByRole('textbox', { name: 'Name of the field release', exact: true })).toBeFocused();
  await expect(form.getByRole('textbox', { name: 'Pointer 1 of the field release', exact: true })).toHaveValue('/release/tag_name');
  await expect(fieldValue(form, 'release')).toHaveText('no event chosen');

  const view = page.getByRole('group', { name: 'View of this ChatConnection' });
  await view.getByRole('button', { name: 'YAML', exact: true }).click();
  await expect(yamlOf(page, 'chatconnection.yaml')).toHaveValue(
    /\n {6}- \{name: comment, from: \[\/comment\/body\]\}\n {6}- \{name: release, from: \[\/release\/tag_name\], kind: id\}\n/);
  await view.getByRole('button', { name: 'Form', exact: true }).click();

  await tryOwn(page, 'webhook', '{"action":"published","release":{"tag_name":"v1.2.0"},"repository":{"full_name":"acme/widgets"},' +
    '"sender":{"login":"octocat"}}', 'X-GitHub-Event: release');
  await expect(fieldValue(form, 'release')).toHaveText('v1.2.0');
  await expect(fieldValue(form, 'number')).toHaveText('reads nothing from this event');

  await form.getByRole('button', { name: 'Back to Binding github-reviews', exact: true }).click();
  await expect(page.getByRole('heading', { level: 1, name: 'Binding github-reviews' })).toBeVisible();
  const field = bindingForm(page, 'github-reviews').getByRole('group', { name: 'Add a rule to match' }).first().getByLabel('Field', { exact: true });
  await expect(field).toBeFocused();
  await expect(field).toHaveValue('release');
});

// A Binding whose webhook connection names no field, with a trigger that has no rule, still has the row that adds a rule, and from it
// the way to the connection's form: with no field to choose, the row says so and adds no rule.
test('a trigger with no rule on a connection with no field leads to the connection', async ({ page }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  await bindingView(page, 'YAML');
  const binding = yamlOf(page, 'binding.yaml');
  const text = await binding.inputValue();
  await binding.fill(text.slice(0, text.indexOf('    triggers:\n')) + '    triggers:\n' +
    '      - type: webhookEvent\n        promptTemplate: Review the pull request.\n' +
    '        limits: {rateLimit: {maxRuns: 10, per: 1h, maxConcurrent: 1}, maxRunsPerDay: 40}\n');
  await page.locator('[data-key="object:chatconnection.yaml#1"]').click();
  await objectView(page, 'ChatConnection', 'YAML');
  const connection = yamlOf(page, 'chatconnection.yaml');
  const conn = await connection.inputValue();
  await connection.fill(conn.slice(0, conn.indexOf('    fields:\n')).replace(/^ {4}thread: .*\n/m, ''));
  // The trigger with no rule matches every event, which the broker warns of; the files load.
  await expect(page.getByRole('banner').getByText(/^1 warning, no problem/)).toBeVisible();
  await page.locator('[data-key="object:binding.yaml#1"]').click();
  await bindingView(page, 'Form');
  const addRow = bindingForm(page, 'github-reviews').getByRole('group', { name: 'Add a rule to match' });
  await expect(addRow).toHaveCount(1);
  await expect(addRow.getByLabel('Field', { exact: true })).toHaveValue('');
  await expect(addRow.getByRole('button', { name: 'Add the rule', exact: true })).toBeDisabled();
  await addRow.getByRole('button', { name: 'Add a field to the connection…', exact: true }).click();
  await expect(connectionForm(page, 'github').getByRole('group', { name: 'Add a field' }).getByRole('textbox', { name: 'Name', exact: true }))
    .toBeFocused();
});

// The form of a webhook connection's fields edits each in place: a pointer added and typed, a header field made to read pointers, a
// kind chosen, a field removed. The YAML view then shows those lines changed, and no other.
test("a webhook connection's form edits its fields in place, line by line", async ({ page }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  await page.locator('[data-key="object:chatconnection.yaml#1"]').click();
  const form = connectionForm(page, 'github');
  await expect(page.getByRole('group', { name: 'View of this ChatConnection' }).getByRole('button', { name: 'Form', exact: true }))
    .toHaveAttribute('aria-pressed', 'true');
  await expect(form.getByRole('heading', { name: /^Fields/ })).toContainText('13 fields of at most 32');

  await form.getByRole('button', { name: 'Add a pointer to the field comment', exact: true }).click();
  const second = form.getByRole('textbox', { name: 'Pointer 2 of the field comment', exact: true });
  await expect(second).toBeFocused();
  await second.fill('/review/body');
  await expect(second).toHaveValue('/review/body');
  const source = form.getByRole('combobox', { name: 'Where the field event is read from', exact: true });
  await source.selectOption({ label: 'JSON Pointers into the body' });
  const pointer = form.getByRole('textbox', { name: 'Pointer 1 of the field event', exact: true });
  await expect(pointer).toBeFocused();
  await expect(form.getByRole('textbox', { name: 'Header of the field event', exact: true })).toHaveCount(0);
  await pointer.fill('/event');
  const kind = form.getByRole('combobox', { name: 'Kind of the field title', exact: true });
  await expect(kind).toHaveValue('1'); // text, the default
  await kind.selectOption({ label: 'id' });
  await expect(kind).toHaveValue('0');
  await form.getByRole('button', { name: 'Remove the field headRef', exact: true }).click();
  await expect(form.getByRole('textbox', { name: 'Name of the field headRef', exact: true })).toHaveCount(0);

  await objectView(page, 'ChatConnection', 'YAML');
  const want = (await recipeText('webhook-github', 'chatconnection.yaml'))
    .replace('{name: comment, from: [/comment/body]}', "{name: comment, from: [/comment/body, '/review/body']}")
    .replace('{name: event, header: X-GitHub-Event, kind: id}', "{name: event, kind: id, from: ['/event']}")
    .replace('{name: title, from: [/pull_request/title, /issue/title]}', '{name: title, from: [/pull_request/title, /issue/title], kind: id}')
    .replace('      - {name: headRef, from: [/pull_request/head/ref]}\n', '');
  await expect(yamlOf(page, 'chatconnection.yaml')).toHaveValue(want);
  await objectView(page, 'ChatConnection', 'Form');
});

// cutOptions are the options of select whose words do not fit in its box, in its own font, inside its padding (which holds the
// chevron): a select shows the chosen option's words cut with an ellipsis when they do not fit.
async function cutOptions(select: Locator): Promise<string[]> {
  return select.evaluate((s: HTMLSelectElement) => {
    const cs = getComputedStyle(s);
    const measure = document.createElement('canvas').getContext('2d')!;
    measure.font = cs.font;
    const room = s.clientWidth - parseFloat(cs.paddingLeft) - parseFloat(cs.paddingRight);
    return [...s.options].filter((o) => measure.measureText(o.text).width > room).map((o) => o.text);
  });
}

// A field's kind reads in full, at a laptop's width, at a narrower one, and in a form too narrow for the table, where each field is a
// block of lines: each kind select of the fields and of the row that adds one shows every option's words whole, and the Kind column's
// header says what each kind is for, on lines of their own, none cut off.
test("a webhook connection's field kinds read in full, with what each kind is for under the Kind header", async ({ page }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  await page.locator('[data-key="object:chatconnection.yaml#1"]').click();
  const form = connectionForm(page, 'github');
  const header = form.getByRole('columnheader', { name: 'Kind', exact: true });
  const help = header.locator('.column-note');
  for (const width of [1440, 1100, 900]) {
    await page.setViewportSize({ width, height: 900 });
    await expect(help.locator('span')).toHaveText(['id: an identifier the thread and the prompt may read',
      'text: free text: rules match it, and the agent gets it as untrusted text (the default)']);
    await expect(help).toBeVisible();
    // Not cut: the note is as wide as its words, and inside the table's scroll box.
    expect(await help.evaluate((n) => n.scrollWidth <= n.clientWidth), `the help's words fit, at ${width}`).toBe(true);
    const wrap = await box(form.locator('.table-wrap'));
    const note = await box(help);
    expect(note.x >= wrap.x && note.x + note.width <= wrap.x + wrap.width, `the help inside the table, at ${width}`).toBe(true);
    const kinds = form.getByRole('combobox', { name: /^Kind of the field / });
    await expect(kinds.first()).toBeVisible();
    for (const kind of await kinds.all()) {
      expect(await cutOptions(kind), `a field's kind cut, at ${width}`).toEqual([]);
      await expect(kind).toHaveAttribute('aria-describedby', (await help.getAttribute('id'))!);
    }
    const title = form.getByRole('combobox', { name: 'Kind of the field title', exact: true });
    await expect(title.locator('option')).toHaveText(['id', 'text (the default)']);
    const add = form.getByRole('group', { name: 'Add a field' }).getByRole('combobox', { name: 'Kind', exact: true });
    await expect(add.locator('option')).toHaveText(['id', 'text (the default)']);
    expect(await cutOptions(add), `the new field's kind cut, at ${width}`).toEqual([]);
  }
});

// While the files do not load no event runs, so a rule's value says there is no result, never that the field is not in the event,
// whether an event is chosen or its report was closed, which leaves none chosen; once they load again, the values come back.
test("while the files do not load, a rule's value says there is no result, not that the field is not in the event", async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 900 });
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  await ranAndDrawn(page, 'github/pull_request.opened');
  const form = bindingForm(page, 'github-reviews');
  const c = triggerControls(page, 'github-reviews');
  await c.heads.nth(1).click();
  await expect(c.heads.nth(1)).toHaveAttribute('aria-expanded', 'true');
  const valueOf = (field: string) => form.getByRole('row')
    .filter({ has: page.getByRole('combobox', { name: 'Field of the rule on ' + field, exact: true }) }).locator('.rule-value');
  const values = form.locator('.rule-value');
  const template = form.locator('[data-key="form:binding.yaml#1|template|spec.chat.triggers[1].promptTemplate"]');
  const text = await template.inputValue();
  // blocked empties the template, which stops the files loading: every value says there is no result. The template put back, the
  // files load again.
  const blocked = async () => {
    await template.fill('');
    await expect(headState(page, 'No result: 1 problem stops the files loading')).toBeVisible();
    await expect(valueOf('comment')).toHaveText('no result');
    await expect(values.filter({ hasText: 'not in this event' })).toHaveCount(0);
    await expect(values.filter({ hasNotText: /^no result$/ })).toHaveCount(0);
    await template.fill(text);
    await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  };
  // The pull request opened has an empty comment, and its event field.
  await expect(valueOf('comment')).toHaveText('""');
  await expect(valueOf('event').first()).toHaveText('pull_request');
  await blocked();
  await expect(valueOf('comment')).toHaveText('""');
  await expect(valueOf('event').first()).toHaveText('pull_request');
  // With the report closed no event is chosen, which the values say, until the files do not load.
  await page.getByRole('region', { name: 'Report of github/pull_request.opened' }).getByRole('button', { name: 'Close the report', exact: true }).click();
  await expect(valueOf('comment')).toHaveText('no event chosen');
  await expect(values.filter({ hasNotText: /^no event chosen$/ })).toHaveCount(0);
  await blocked();
  await expect(valueOf('comment')).toHaveText('no event chosen');
});

// A trigger's limits say in words what each is, with its name in the YAML beside the words, smaller, and the window's label says the
// bounds the API holds it to.
test("a trigger's limits are labelled in words, with each one's YAML name beside them and the window's bounds", async ({ page }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  const limits = bindingForm(page, 'github-reviews').locator('li.trigger').first().locator('.form-group')
    .filter({ has: page.getByRole('heading', { name: 'Limits', exact: true }) });
  await expect(limits.locator('.form-label')).toHaveText(['Runs in a window maxRuns', 'Window (such as 1h; 10s to 24h) per',
    'At once maxConcurrent', 'Runs a day (0: no cap) maxRunsPerDay']);
  await expect(limits.getByLabel('Runs in a window maxRuns', { exact: true })).toHaveValue('10');
  await expect(limits.getByLabel('Window (such as 1h; 10s to 24h) per', { exact: true })).toHaveValue('1h');
  await expect(limits.getByLabel('At once maxConcurrent', { exact: true })).toHaveValue('1');
  await expect(limits.getByLabel('Runs a day (0: no cap) maxRunsPerDay', { exact: true })).toHaveValue('40');
  for (const name of await limits.locator('.yaml-name').all()) {
    const style = await name.evaluate((n) => {
      const own = getComputedStyle(n);
      return { size: parseFloat(own.fontSize), label: parseFloat(getComputedStyle(n.parentElement!).fontSize), mono: own.fontFamily };
    });
    expect(style.size, 'the YAML name smaller than the words').toBeLessThan(style.label);
    expect(style.mono).toContain('JetBrains Mono');
  }
});

// A problem of the open Binding whose path has a control in the form shows under that control, in red, with the engine's message, and
// names it for a screen reader; the list at the top still has it. A problem in a trigger that is closed shows under the trigger's
// heading. Choosing the problem opens the trigger, scrolls the control to the middle of the editor and focuses it.
test('a problem shows under its control in the form, and choosing it centres the control and focuses it', async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 900 });
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  const form = bindingForm(page, 'github-reviews');
  const c = triggerControls(page, 'github-reviews');
  await c.heads.nth(1).click();
  await expect(c.heads.nth(1)).toHaveAttribute('aria-expanded', 'true');
  const template = form.locator('[data-key="form:binding.yaml#1|template|spec.chat.triggers[1].promptTemplate"]');
  await template.fill('');
  await expect(headState(page, 'No result: 1 problem stops the files loading')).toBeVisible();
  await expect(page.locator('[data-key="problem:0"]')).toContainText('spec.chat.triggers[1].promptTemplate');
  const note = form.locator('p.field-note.bad-text.problem-note');
  await expect(note).toHaveCount(1);
  await expect(note).toHaveText('Problem: required');
  // Under the template box: the note follows it in the field, and the box names it.
  expect(await template.evaluate((n) => n.nextElementSibling !== null && n.nextElementSibling.classList.contains('problem-note'))).toBe(true);
  const id = await note.getAttribute('id');
  expect((await template.getAttribute('aria-describedby'))!.split(' ')).toContain(id);
  await expect(template).toHaveAttribute('aria-invalid', 'true');
  // Closed, the trigger says the problem under its heading.
  await c.heads.nth(1).click();
  await expect(c.heads.nth(1)).toHaveAttribute('aria-expanded', 'false');
  await expect(template).toHaveCount(0);
  await expect(form.locator('li.trigger').nth(1).locator('p.problem-note')).toHaveText('Problem: required');
  // Show the problem: the trigger opens, and the template box is focused in the middle of the editor.
  await page.evaluate(() => {
    window.scrollTo(0, 0);
    document.querySelector('.editor')!.scrollTop = 0;
  });
  await page.locator('[data-key="problem:0"]').click();
  await expect(c.heads.nth(1)).toHaveAttribute('aria-expanded', 'true');
  await expect(template).toBeFocused();
  await expect(template).toBeInViewport({ ratio: 1 });
  const editor = await box(page.locator('.editor'));
  const area = await box(template);
  const visibleTop = Math.max(editor.y, 0);
  const visibleBottom = Math.min(editor.y + editor.height, 900);
  const middle = (visibleTop + visibleBottom) / 2;
  expect(Math.abs(area.y + area.height / 2 - middle), 'the template box in the middle of the editor').toBeLessThan((visibleBottom - visibleTop) / 4);
});

// A problem of a field leads to its control in the connection's form, and one elsewhere in the connection to the YAML view at its line.
test("a problem of a webhook connection's field opens the form at the field", async ({ page }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  await page.locator('[data-key="object:chatconnection.yaml#1"]').click();
  const form = connectionForm(page, 'github');
  await form.getByRole('textbox', { name: 'Pointer 1 of the field draft', exact: true }).fill('draft');
  await expect(headState(page, 'No result: 1 problem stops the files loading')).toBeVisible();
  const problem = page.locator('[data-key="problem:0"]');
  await expect(problem).toContainText('spec.webhook.fields[4].from');
  // The problem shows under the pointer, the control the field's from has.
  const pointer = form.getByRole('textbox', { name: 'Pointer 1 of the field draft', exact: true });
  const note = form.locator('p.field-note.bad-text.problem-note');
  await expect(note).toHaveCount(1);
  expect(await pointer.evaluate((n) => n.nextElementSibling !== null && n.nextElementSibling.classList.contains('problem-note'))).toBe(true);
  await form.getByRole('textbox', { name: 'Name of the field draft', exact: true }).focus();
  await problem.click();
  await expect(form.getByRole('textbox', { name: 'Pointer 1 of the field draft', exact: true })).toBeFocused();
});

// A Slack connection has no form: it opens in its YAML view, with no switch.
test('a Slack connection has no form', async ({ page }) => {
  await openRecipe(page, 'prompt-agent');
  await page.locator('[data-key="object:chatconnection.yaml#1"]').click();
  await expect(page.getByRole('heading', { level: 1, name: /^ChatConnection / })).toBeVisible();
  await expect(yamlOf(page, 'chatconnection.yaml')).toBeVisible();
  await expect(page.getByRole('group', { name: 'View of this ChatConnection' })).toHaveCount(0);
  await expect(page.getByRole('region', { name: /^ChatConnection / })).toHaveCount(0);
});

// objectKeys is the data-key of each object's button in the objects band, in the order drawn.
function objectKeys(page: Page) {
  return page.getByRole('navigation', { name: 'Objects' }).locator('[data-key^="object:"]')
    .evaluateAll((nodes) => nodes.map((n) => (n as HTMLElement).dataset.key));
}

// addOffer opens the add form if it is closed, and adds the offer, as the form starts it.
async function addOffer(page: Page, offer: string): Promise<void> {
  const form = page.getByRole('form', { name: 'Add an object' });
  if (!(await form.isVisible())) {
    await page.locator('[data-key="add-toggle"]').click();
  }
  await form.locator('[data-key="add-offer"]').selectOption(offer);
  await form.locator('[data-key="add-submit"]').click();
  await expect(form).toBeHidden();
}

test('with no Binding yet, the band lists the connection before the backend, in the route\'s order', async ({ page }) => {
  await page.locator('[data-key="start-empty"]').click();
  // The files are in the order of their names, the backend's first.
  await addOffer(page, 'AgentBackend/a2a');
  await addOffer(page, 'ChatConnection/webhook-github');
  const nav = page.getByRole('navigation', { name: 'Objects' });
  await expect(nav.getByText('No route: the set has no Binding yet.', { exact: true })).toBeVisible();
  await expect.poll(() => objectKeys(page)).toEqual(['object:chatconnection-github.yaml#1', 'object:agentbackend-agent.yaml#1']);
});

test('while the files do not load, the band lists the objects in the route\'s order, each kind by name', async ({ page }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  const nav = page.getByRole('navigation', { name: 'Objects' });
  // With a route, the objects not on it follow it.
  // The files' order is bitbucket, slack, then github's chatconnection.yaml ('-' sorts before '.'); the names' order puts github
  // before slack.
  await addOffer(page, 'ChatConnection/webhook-bitbucket');
  await expect(page.getByRole('heading', { level: 1, name: /^ChatConnection bitbucket/ })).toBeVisible();
  await addOffer(page, 'ChatConnection/slack');
  await expect(page.getByRole('heading', { level: 1, name: /^ChatConnection slack/ })).toBeVisible();
  await nav.locator('[data-key="object:binding.yaml#1"]').click();
  await expect(routeOf(page)).toHaveCount(1);
  await expect.poll(() => objectKeys(page)).toEqual(['object:chatconnection.yaml#1', 'object:binding.yaml#1', 'object:agentbackend.yaml#1',
    'object:chatconnection-bitbucket.yaml#1', 'object:chatconnection-slack.yaml#1']);
  // With none, every object is in the route's order, the connections by name: not the files' order, which puts the backend first
  // and slack before github.
  await bindingView(page, 'YAML');
  const yaml = yamlOf(page, 'binding.yaml');
  await yaml.fill((await yaml.inputValue()) + 'spec: [\n');
  await expect(nav.getByText('No route: the files do not load.', { exact: true })).toBeVisible();
  await expect(routeOf(page)).toHaveCount(0);
  await expect.poll(() => objectKeys(page)).toEqual(['object:chatconnection-bitbucket.yaml#1', 'object:chatconnection.yaml#1',
    'object:chatconnection-slack.yaml#1', 'object:binding.yaml#1', 'object:agentbackend.yaml#1']);
});

test("a Binding added from an empty start, with a typo in its YAML, shows the problem and its YAML, and the page throws nothing", async ({ page }) => {
  await addThree(page);
  await bindingView(page, 'YAML');
  const yaml = yamlOf(page, 'binding-github.yaml');
  const text = await yaml.inputValue();
  await yaml.fill(text + 'spec: [\n');
  const nav = page.getByRole('navigation', { name: 'Objects' });
  await expect(nav.getByText('No route: the files do not load.', { exact: true })).toBeVisible();
  await expect(page.locator('[data-key="problem:0"]')).toContainText('binding-github.yaml');
  await expect(page.getByText('The form returns when the YAML parses.', { exact: true })).toBeVisible();
  await expect(yaml).toBeVisible();
  await expect.poll(() => objectKeys(page)).toEqual(['object:chatconnection-github.yaml#1', 'object:binding-github.yaml#1',
    'object:agentbackend-agent.yaml#1']);
  // Fixed, the route and the form come back. The fixture fails the test on any error the page threw.
  await yaml.fill(text);
  await expect(routeOf(page)).toHaveCount(1);
  await bindingView(page, 'Form');
  await expect(bindingForm(page, 'github').getByRole('textbox', { name: 'Channel', exact: true })).toBeVisible();
});

test("a Binding added from the start screen takes its connection's name, and the name follows the connection chosen until one is typed", async ({ page }) => {
  await addThree(page);
  await expect(page.getByRole('heading', { level: 1, name: /^Binding github/ })).toBeVisible();
  await expect(page.locator('.editor-head .file-name')).toHaveText('binding-github.yaml');

  const form = page.getByRole('form', { name: 'Add an object' });
  await page.locator('[data-key="add-toggle"]').click();
  await form.locator('[data-key="add-offer"]').selectOption('ChatConnection/slack');
  await form.locator('[data-key="add-submit"]').click();
  await expect(form).toBeHidden();
  // Add a Binding beside the connection no Binding uses chooses it, and its name.
  await page.locator('[data-key="add-binding:chatconnection-slack.yaml#1"]').click();
  const name = form.locator('[data-key="add-input:name"]');
  const connection = form.locator('[data-key="add-input:connection"]');
  await expect(connection).toHaveValue('ChatConnection/default/slack');
  await expect(name).toHaveValue('slack');
  await connection.selectOption('ChatConnection/default/github');
  await expect(name).toHaveValue('github-2');
  // A name typed is kept over the connection chosen, and over the form drawn again: another offer chosen, and this one again.
  const offer = form.locator('[data-key="add-offer"]');
  const binding = await offer.inputValue();
  const redraw = async () => {
    await offer.selectOption('AgentBackend/a2a');
    await expect(form.locator('[data-key="add-input:connection"]')).toHaveCount(0);
    await offer.selectOption(binding);
  };
  await name.fill('reviews');
  await connection.selectOption('ChatConnection/default/slack');
  await expect(name).toHaveValue('reviews');
  await redraw();
  await expect(name, 'a name typed, after the form is drawn again').toHaveValue('reviews');
  await name.fill('');
  await connection.selectOption('ChatConnection/default/github');
  await expect(name, 'a name typed and emptied is still the person\'s').toHaveValue('');
  await redraw();
  await expect(name, 'a name emptied, after the form is drawn again').toHaveValue('');
});

// signal is the colour of the border of a rule that missed an event that did not come out as expected.
const signal = 'rgb(229, 72, 77)';

// An exclude rule turned the event away; a match rule that does not hold did not match it. The words are the form's, the report's and
// the route's alike.
test('a rule that missed the event says which way, and is red only when the event did not come out as expected', async ({ page }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  const head = page.locator('[data-key="form:binding.yaml#1|trigger|spec.chat.triggers[0]"]');
  const excludeRow = page.locator('tr', { has: excludeOf(page) });
  const actionRow = page.locator('tr', { has: actionOf(page) });
  // The muted colour, read from a span of the class muted that the test adds and takes away, which no draw replaces: a node of
  // the form, read while the form draws again, is detached and has no colour.
  const muted = await page.evaluate(() => {
    const probe = document.body.appendChild(document.createElement('span'));
    probe.className = 'muted';
    const colour = getComputedStyle(probe).color;
    probe.remove();
    return colour;
  });
  // The draft pull request is excluded, as its expectation says: trigger 0's exclude turned it away, which the form says in words
  // and an icon, in no red.
  await page.locator('[data-key="event:github/pull_request.draft"]').click();
  await expect(page.getByRole('region', { name: 'Report of github/pull_request.draft' }).getByText(/^As your kept event expects: excluded/)).toBeVisible();
  await expect(head.getByText('turned the event away', { exact: true })).toHaveClass(/\bpill plain\b/);
  const said = excludeRow.getByText('Turned it away', { exact: true });
  await expect(said).toBeVisible();
  await expect(said).toHaveCSS('color', muted);
  await expect(said.locator('svg')).toBeVisible();
  await expect(excludeOf(page)).not.toHaveCSS('border-top-color', signal);
  await expect(routeOf(page).getByRole('button', { name: /^Open Binding github-reviews, excluded: 2 triggers did not take it / })).toBeVisible();
  // Matched only on closed, it is unmatched, against its expectation: the rule on action did not match it, in red, and nothing says
  // it was turned away.
  await actionOf(page).fill('^closed$');
  await expect(headState(page, '2 of 3 example events not as expected')).toBeVisible();
  const report = page.getByRole('region', { name: 'Report of github/pull_request.draft' });
  await expect(report.getByText('Not as your kept event expects:', { exact: true })).toBeVisible();
  await expect(report.getByText(/^trigger 0: match action \^closed\$ did not match opened$/)).toBeVisible();
  await expect(report.getByRole('heading', { name: 'No turn' })).toBeVisible();
  await expect(report.getByText('A turn is the message the agent is sent.', { exact: true })).toBeVisible();
  await expect(head.getByText('did not match the event', { exact: true })).toHaveClass(/\bpill bad\b/);
  await expect(actionRow.getByText('Did not match', { exact: true })).not.toHaveCSS('color', muted);
  await expect(actionOf(page)).toHaveCSS('border-top-color', signal);
  await expect(routeOf(page).getByRole('button', { name: /^Open Binding github-reviews, 2 triggers did not match / })).toBeVisible();
  for (const where of [page.locator('.editor'), report, routeOf(page)]) {
    await expect(where.getByText(/turned/i)).toHaveCount(0);
  }
});

// tryOwn tries an event of the person's own, of kind (the value of its choice), and returns the report of it.
async function tryOwn(page: Page, kind: string, body: string, headers = '') {
  await page.getByRole('button', { name: 'Try an event of your own' }).click();
  const form = page.locator('#own-form');
  await form.getByLabel('Kind', { exact: true }).selectOption(kind);
  if (headers !== '') {
    await form.getByLabel('Headers, one "Name: value" a line').fill(headers);
  }
  await form.getByLabel('The body').fill(body);
  await form.getByRole('button', { name: 'Try it', exact: true }).click();
  return page.getByRole('region', { name: 'Report of your event' });
}

test('an event the connection drops says its outcome, with what the connection read open in the cause\'s place, and the way to its channel', async ({ page }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  const report = await tryOwn(page, 'webhook', '{"action":"opened"}', 'X-GitHub-Event: pull_request');
  await expect(report.locator('.outcome')).toHaveText('Outcome: dropped by the connection (unmapped)');
  await expect(report.getByRole('heading', { name: 'Decode: what the connection read from the event' })).toBeVisible();
  await expect(report.getByText('Dropped by the connection (unmapped: no_channel).', { exact: true })).toBeVisible();
  await expect(report.getByText('Its channel comes from /repository/full_name: this event has no channel there.', { exact: true })).toBeVisible();
  await expect(report.getByRole('button', { name: /^What the connection read/ })).toHaveCount(0);

  // The channel has no form: its button opens the connection's YAML view, the caret at the start of the channel's line.
  await report.getByRole('button', { name: 'Open the channel\'s line', exact: true }).click();
  await expect(page.getByRole('heading', { level: 1, name: 'ChatConnection github' })).toBeVisible();
  const yaml = yamlOf(page, 'chatconnection.yaml');
  await expect(yaml).toBeFocused();
  const text = await yaml.inputValue();
  expect(await yaml.evaluate((n: HTMLTextAreaElement) => n.selectionStart), 'the caret at the channel\'s line')
    .toBe(text.indexOf('    channel: '));
});

test('an event with no expectation that a trigger takes says its outcome, and folds what the connection read', async ({ page }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  const report = await tryOwn(page, 'webhook',
    '{"action":"opened","repository":{"full_name":"acme/widgets"},"sender":{"login":"octocat"},"pull_request":{"number":7,"draft":false}}',
    'X-GitHub-Event: pull_request');
  await expect(report.locator('.outcome')).toHaveText('Outcome: matched by trigger 0');
  await expect(report.getByText('trigger 0 (webhookEvent) matches it', { exact: true })).toBeVisible();
  await expect(report.getByRole('button', { name: /^What the connection read \(\d+ fields\)$/ })).toHaveAttribute('aria-expanded', 'false');
});

// An event with no value in the thread's field, on a connection that keeps such an event, is a thread of its own: its thread is the
// event's own ID, and the report says why.
test("an event kept without its thread says it is the event's own thread", async ({ page }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  const report = await tryOwn(page, 'webhook',
    '{"action":"created","repository":{"full_name":"acme/widgets"},"sender":{"login":"octocat"},' +
    '"issue":{"pull_request":{"html_url":"https://github.com/acme/widgets/pull/7"}},' +
    '"comment":{"body":"@acme-review-agent please look","user":{"login":"octocat"}}}',
    'X-GitHub-Event: issue_comment');
  await expect(report.locator('.outcome')).toHaveText('Outcome: matched by trigger 1');
  await expect(report.getByText(/^[0-9a-f]{64} \(the event's own: it has no value in the thread's field number, and the connection keeps such an event\)$/))
    .toBeVisible();
});

// A release on a GitHub connection that drops an event without its thread is dropped: the report says so first, which field the thread
// comes from and that the event does not have it, and Change the thread opens the connection's form at what happens to such an event.
// Kept there, the event reaches the triggers.
test('a drop of the thread says which field it comes from, and Change the thread keeps such an event', async ({ page }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  await page.locator('[data-key="object:chatconnection.yaml#1"]').click();
  await objectView(page, 'ChatConnection', 'YAML');
  const yaml = yamlOf(page, 'chatconnection.yaml');
  const text = await yaml.inputValue();
  await yaml.fill(text.replace('prefix: pr-, whenMissing: keep}', 'prefix: pr-}'));
  await objectView(page, 'ChatConnection', 'Form');
  const form = connectionForm(page, 'github');
  const missing = form.getByRole('combobox', { name: 'An event without it', exact: true });
  await expect(missing.locator('option:checked')).toHaveText('drop it (the default)');
  await page.locator('[data-key="object:binding.yaml#1"]').click();
  await expect(page.getByRole('heading', { level: 1, name: 'Binding github-reviews' })).toBeVisible();

  const report = await tryOwn(page, 'webhook', '{"action":"published","release":{"tag_name":"v1.2.0"},"repository":{"full_name":"acme/widgets"},' +
    '"sender":{"login":"octocat"}}', 'X-GitHub-Event: release');
  await expect(report.locator('.outcome')).toHaveText('Outcome: dropped by the connection (unmapped)');
  await expect(report.getByText('Dropped by the connection (unmapped: no_thread).', { exact: true })).toBeVisible();
  // The event's row leads with the drop too, on one line as a sample's longer words are, at both widths the page is laid out for.
  const own = page.locator('[data-key="event:own"] .pill');
  const sample = page.locator('[data-key="event:github/pull_request.opened"] .pill');
  await expect(own).toHaveText('dropped (unmapped)');
  const size = page.viewportSize()!;
  for (const width of [1440, 1100]) {
    await page.setViewportSize({ width, height: 900 });
    const [a, b] = [await own.boundingBox(), await sample.boundingBox()];
    const line = await sample.evaluate((n) => parseFloat(getComputedStyle(n).lineHeight));
    expect(b!.height, `${await sample.textContent()} at ${width}px is one line`).toBeLessThan(2 * line);
    expect(a!.height, `the row's mark at ${width}px, against ${await sample.textContent()}`).toBe(b!.height);
  }
  await page.setViewportSize(size);
  await expect(report.getByText('Its thread comes from the field number (/pull_request/number, /issue/number), which this event does not' +
    ' have, and the connection keeps no event without it.', { exact: true })).toBeVisible();
  await expect(routeOf(page).getByRole('button', { name: /^Open ChatConnection github, dropped: no thread in it / })).toBeVisible();

  await report.getByRole('button', { name: 'Change the thread', exact: true }).click();
  await expect(page.getByRole('heading', { level: 1, name: 'ChatConnection github' })).toBeVisible();
  await expect(missing).toBeFocused();
  await expect(form.getByRole('combobox', { name: 'Field', exact: true }).locator('option:checked')).toHaveText('number');
  await expect(form.getByRole('textbox', { name: 'Prefix', exact: true })).toHaveValue('pr-');
  await missing.selectOption({ label: 'keep it as a thread of its own' });
  await expect(missing.locator('option:checked')).toHaveText('keep it as a thread of its own');
  await objectView(page, 'ChatConnection', 'YAML');
  await expect(yaml).toHaveValue(text);
  await objectView(page, 'ChatConnection', 'Form');

  await page.locator('[data-key="object:binding.yaml#1"]').click();
  await expect(page.getByRole('heading', { level: 1, name: 'Binding github-reviews' })).toBeVisible();
  await expect(report.locator('.outcome')).toHaveText('Outcome: unmatched');
  await expect(routeOf(page).getByRole('button', { name: /^Open Binding github-reviews, 2 triggers did not match / })).toBeVisible();
});

// A thread whose value fails the id check is dropped whatever happens to an event without the thread: Change the thread leads to the
// field it comes from.
test('a thread that fails the id check says so, and Change the thread leads to its field', async ({ page }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  const report = await tryOwn(page, 'webhook', '{"action":"opened","repository":{"full_name":"acme/widgets"},"sender":{"login":"octocat"},' +
    '"pull_request":{"number":"a b"}}', 'X-GitHub-Event: pull_request');
  await expect(report.getByText('Dropped by the connection (unmapped: bad_id).', { exact: true })).toBeVisible();
  await expect(report.getByText('Its thread comes from the field number (/pull_request/number, /issue/number), whose value in this event' +
    ' fails the id check or holds a colon.', { exact: true })).toBeVisible();
  await report.getByRole('button', { name: 'Change the thread', exact: true }).click();
  await expect(page.getByRole('heading', { level: 1, name: 'ChatConnection github' })).toBeVisible();
  await expect(connectionForm(page, 'github').getByRole('combobox', { name: 'Field', exact: true })).toBeFocused();
});

// The form of a webhook connection edits its thread: the field, of the connection's id fields, and the prefix; none removes the thread,
// and choosing a field again writes it back in block style. A problem of the thread opens the form at its field.
test("a webhook connection's form edits its thread, and none removes it", async ({ page }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  await page.locator('[data-key="object:chatconnection.yaml#1"]').click();
  const form = connectionForm(page, 'github');
  const field = form.getByRole('combobox', { name: 'Field', exact: true });
  await expect(field.locator('option')).toHaveText(['none: every event is a thread of its own', 'event', 'action', 'number', 'prNumber',
    'draft', 'repo', 'headSHA', 'baseSHA']);
  await field.selectOption({ label: 'prNumber' });
  await expect(field.locator('option:checked')).toHaveText('prNumber');
  const prefix = form.getByRole('textbox', { name: 'Prefix', exact: true });
  await prefix.fill('pull-');
  await objectView(page, 'ChatConnection', 'YAML');
  const yaml = yamlOf(page, 'chatconnection.yaml');
  const recipe = await recipeText('webhook-github', 'chatconnection.yaml');
  await expect(yaml).toHaveValue(recipe.replace('{field: number, prefix: pr-,', '{field: prNumber, prefix: pull-,'));
  await objectView(page, 'ChatConnection', 'Form');

  await field.selectOption({ label: 'none: every event is a thread of its own' });
  await expect(form.getByRole('textbox', { name: 'Prefix', exact: true })).toHaveCount(0);
  await expect(field).toBeFocused();
  await field.selectOption({ label: 'number' });
  await expect(prefix).toHaveValue('');
  await objectView(page, 'ChatConnection', 'YAML');
  await expect(yaml).toHaveValue(recipe
    .replace(/^ {4}thread: .*\n/m, '    # a session per pull request (pr-42), or per event without one\n')
    .replace('      - {name: comment, from: [/comment/body]}\n', '      - {name: comment, from: [/comment/body]}\n    thread:\n      field: number\n'));

  // A thread whose field is not an id field is a problem, shown as it is, and choosing the problem opens the form at the field.
  await yaml.fill((await yaml.inputValue()).replace('      field: number\n', '      field: title\n'));
  await expect(headState(page, 'No result: 1 problem stops the files loading')).toBeVisible();
  await objectView(page, 'ChatConnection', 'Form');
  await expect(field.locator('option:checked')).toHaveText('title (not an id field)');
  const problem = page.locator('[data-key="problem:0"]');
  await expect(problem).toContainText('spec.webhook.thread.field');
  await problem.click();
  await expect(field).toBeFocused();
});

test('a ChatConnection shows what the connection read open, with no fold', async ({ page }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  await page.locator('[data-key="object:chatconnection.yaml#1"]').click();
  await page.locator('[data-key="event:github/pull_request.opened"]').click();
  const report = page.getByRole('region', { name: 'Report of github/pull_request.opened' });
  await expect(report.getByRole('heading', { name: 'Decode: what the connection read from the event' })).toBeVisible();
  await expect(report.getByRole('table')).toBeVisible();
  await expect(report.getByRole('button', { name: /^What the connection read/ })).toHaveCount(0);
});

test('a message the Slack adapter drops shows the message open', async ({ page }) => {
  await openRecipe(page, 'custom-bot-trigger');
  await expect(headState(page, 'Works with its example events · 3 values to fill')).toBeVisible();
  const report = await tryOwn(page, 'slackJSON', '{"type":"message","subtype":"channel_join","user":"U1","text":"joined","ts":"1700000000.000200"}');
  await expect(report.locator('.outcome')).toHaveText('Outcome: dropped by the connection (ignored)');
  await expect(page.locator('[data-key="event:own"] .pill')).toHaveText('dropped (ignored)');
  await expect(report.getByRole('heading', { name: 'Message, as the Slack adapter hands it on' })).toBeVisible();
  await expect(report.getByRole('button', { name: /^Message, as the Slack adapter hands it on/ })).toHaveCount(0);
});

// A bot's reply in a thread is ignored by the triggers, not dropped by the connection: its outcome and its row keep the word, and,
// kept, it is one that no trigger takes.
test("a bot's reply in a thread is ignored, not dropped, and kept as no trigger", async ({ page }) => {
  await openRecipe(page, 'custom-bot-trigger');
  await expect(headState(page, 'Works with its example events · 3 values to fill')).toBeVisible();
  const report = await tryOwn(page, 'slackJSON', '{"type":"message","subtype":"bot_message","bot_id":"B0REPLACEME","text":"retrying",' +
    '"ts":"1700000000.000300","thread_ts":"1700000000.000200"}');
  await expect(report.locator('.outcome')).toHaveText('Outcome: ignored');
  await expect(report.getByText('A bot\'s reply in a thread, on which no botMessage trigger is tried.', { exact: true })).toBeVisible();
  await expect(page.locator('[data-key="event:own"] .pill')).toHaveText('ignored');

  // A Slack message's JSON is not kept: the same reply, as a message case, is.
  const own = page.locator('#own-form');
  await own.getByLabel('Kind', { exact: true }).selectOption('case');
  await own.getByLabel('The case').fill('name: a bot reply in a thread\nbinding: agent-kourier/ci-failures\nmessage:\n  bot: B0REPLACEME\n' +
    '  title: Retrying\n  inThread: true\n');
  await own.getByRole('button', { name: 'Try it', exact: true }).click();
  const keep = page.getByRole('form', { name: 'Keep it as an example event' });
  await expect(keep.getByText(/^It will be kept as: your message case/)).toBeVisible();
  await expect(report.locator('.outcome')).toHaveText('Outcome: ignored');
  await keep.getByLabel('What is this event?').fill('a bot reply in a thread');
  await keep.getByRole('button', { name: /^Keep / }).click();
  const entry = page.locator('[data-key^="event:ci-failures/"]');
  await expect(entry.locator('.pill')).toHaveText('ignored, no trigger, as kept');
});

// ownForm opens the form of an event of the person's own, and returns it.
async function ownForm(page: Page) {
  await page.getByRole('button', { name: 'Try an event of your own' }).click();
  const form = page.locator('#own-form');
  await expect(form).toBeVisible();
  return form;
}

// replaceOwn is the question asked before Copy this event to edit replaces what the own-event form holds.
function replaceOwn(page: Page) {
  return page.getByRole('dialog', { name: 'Replace what you typed?' });
}

test('Copy this event to edit fills the own-event form with the example event shown, which runs to the same outcome', async ({ page }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  const example = page.getByRole('region', { name: 'Report of github/pull_request.opened' });
  await expect(example.getByText(/^As your kept event expects: matched, trigger 0,/)).toBeVisible();
  await expect(example.getByText('trigger 0 (webhookEvent) matches it', { exact: true })).toBeVisible();
  // The report says what a turn is where it first shows one.
  await expect(example.getByRole('heading', { name: 'First turn, as the agent would get it' })).toBeVisible();
  await expect(example.getByText('A turn is the message the agent is sent.', { exact: true })).toBeVisible();
  // The first turn's tags carry a random part of their own in each report.
  const turn = async (report: Locator) => (await report.getByRole('region', { name: 'First turn' }).textContent())!.replace(/untrusted-data-[0-9a-f]+/g, 'tag');
  const exampleTurn = await turn(example);
  await example.getByRole('button', { name: 'Show the event' }).click();
  const shown = await page.locator('[data-key="event-text:github/pull_request.opened"]').textContent();

  const form = await ownForm(page);
  // The form names no command: it says how the event runs in the page's words.
  await expect(form.getByText('It runs against the files as they are now, as an example event does. It is held in memory while the page runs, ' +
    'and written to the directory only when you keep it and save.', { exact: true })).toBeVisible();
  await expect(form.getByLabel('Kind').locator('option')).toHaveText(['A webhook event: its headers and body', "A Slack bot's message (YAML)",
    'A Slack message\'s JSON, as Slack\'s API returns it']);
  await expect(form.getByText(/agent-kourier/)).toHaveCount(0);
  const start = form.getByRole('button', { name: 'Copy this event to edit' });
  // Beside it, the event's name and what it does, which a screen reader hears as its description.
  const hint = 'Fills Headers and Body below. Nothing runs until you press Try it.';
  await expect(form.getByText(hint, { exact: true })).toBeVisible();
  await expect(start).toHaveAccessibleDescription('github/pull_request.opened ' + hint);
  await start.click();
  await expect(replaceOwn(page), 'a question over an empty form').toHaveCount(0);
  await expect(form.getByLabel('Kind')).toHaveValue('webhook');
  const headers = form.getByLabel('Headers, one "Name: value" a line');
  await expect(headers).toBeFocused();
  await expect(headers).toHaveValue(/^X-GitHub-Event: pull_request\n/);
  expect((await headers.inputValue()) + '\n\n' + (await form.getByLabel('The body').inputValue()), 'the form against the event shown').toBe(shown);

  await form.getByRole('button', { name: 'Try it', exact: true }).click();
  const own = page.getByRole('region', { name: 'Report of your event' });
  await expect(own.locator('.outcome')).toHaveText('Outcome: matched by trigger 0');
  await expect(own.getByText('trigger 0 (webhookEvent) matches it', { exact: true })).toBeVisible();
  expect(await turn(own), 'the first turn of the event started from the example').toBe(exampleTurn);
  await expect(form.getByRole('button', { name: 'Copy this event to edit' }), 'Copy your own event').toBeHidden();
});

test('an event of your own kept on the page is saved, read again at the next start, and kept again once it misses', async ({ page, ui }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  const form = await ownForm(page);
  await form.getByRole('button', { name: 'Copy this event to edit' }).click();
  // A header the connection does not read is not kept, and the page says so.
  const headers = form.getByLabel('Headers, one "Name: value" a line');
  await headers.fill((await headers.inputValue()) + '\nX-Api-Key: not-a-real-key');
  await form.getByRole('button', { name: 'Try it', exact: true }).click();
  const own = page.getByRole('region', { name: 'Report of your event' });
  await expect(own.locator('.outcome')).toHaveText('Outcome: matched by trigger 0');

  // Keep this event: what it is, and where it goes.
  const keep = page.getByRole('form', { name: 'Keep it as an example event' });
  await expect(keep.getByText("Kept events are saved in the set's directory, under examples/, which may be committed.", { exact: false })).toBeVisible();
  const description = keep.getByLabel('What is this event?');
  await expect(description).toHaveAttribute('placeholder', 'e.g. a release published');
  // The event copied is the recipe's kept one, whose description the copy fills in: emptied, Keep is refused.
  await expect(description).toHaveValue('a pull request opened');
  await description.fill('');
  await keep.getByRole('button', { name: 'Keep this event' }).click();
  await expect(keep.getByRole('alert')).toHaveText('Not kept: what the event is: it is required.');
  await allowRefusal(ui.problems, 422, '/api/change');
  await description.fill('a pull request opened by hand');
  await keep.getByRole('button', { name: 'Keep this event' }).click();
  const name = 'github-reviews/a-pull-request-opened-by-hand';
  const entry = page.locator(`[data-key="event:${name}"]`);
  await expect(entry).toContainText('a pull request opened by hand, which trigger 0 matches · kept in examples/');
  await expect(page.getByRole('heading', { name: 'Your example events' })).toBeVisible();
  await expect(page.getByRole('status').filter({ hasText: 'Kept without' })).toHaveText('Kept without X-Api-Key: a kept event keeps only ' +
    'the headers its connection reads for a field or the delivery, and never the signature.');
  // Kept, the event is listed once, as the kept event, and the form of an event of one's own is empty.
  await expect(page.locator('[data-key="event:own"]')).toHaveCount(0);
  await expect(keep).toBeHidden();
  await expect(form.getByLabel('The body')).toHaveValue('');
  await expect(page.locator('#keep-description')).toHaveValue('');
  await expect(headState(page, 'No problem, 4 example events as expected')).toBeVisible();

  await page.locator('[data-key="save-open"]').click();
  const panel = page.getByRole('region', { name: 'Save to the directory' });
  await expect(panel.getByRole('heading', { name: `examples/cases/${name}.json new file` })).toBeVisible();
  await expect(panel.getByRole('heading', { name: 'examples/index.yaml new file' })).toBeVisible();
  await page.locator('[data-key="save-confirm"]').click();
  await expect(headState(page, 'Saved 8 files')).toBeVisible();
  const index = await readFile(path.join(ui.dir, 'examples', 'index.yaml'), 'utf8');
  expect(index).toContain('event: a pull request opened by hand');
  expect(index).not.toMatch(/signature|X-Api-Key|not-a-real-key/i);
  expect(index).toContain('read: true');

  // A second run of the page on the directory reads the kept event, and it holds there.
  const again = await startServer(ui.dir);
  try {
    await page.evaluate((to) => window.location.assign(to), again.address);
    await expect(headState(page, 'No problem, 4 example events as expected')).toBeVisible();
    await expect(entry).toContainText('kept in examples/');
    // The opened trigger no longer takes an opened pull request: the kept event misses, as the built-in ones of an opened one do.
    await bindingView(page, 'YAML');
    const yaml = yamlOf(page, 'binding.yaml');
    const text = await yaml.inputValue();
    await yaml.fill(text.replace('(opened|reopened|', () => '(reopened|'));
    await expect(headState(page, '3 of 4 example events not as expected')).toBeVisible();
    // The kept events are listed in their index's order, the recipe's first: the one kept by hand is chosen.
    await entry.click();
    await expect(entry).toHaveAttribute('aria-expanded', 'true');
    const report = page.getByRole('region', { name: 'Report of ' + name });
    await expect(report.getByText('Not as your kept event expects:', { exact: true })).toBeVisible();
    await report.getByRole('button', { name: 'Keep what it comes to now' }).click();
    await expect(headState(page, '2 of 4 example events not as expected')).toBeVisible();
    await expect(report.getByText(/^As your kept event expects: unmatched/)).toBeVisible();

    // Removed, its file is gone at the next save, which says so.
    await page.getByRole('button', { name: 'Remove the kept event ' + name }).click();
    await expect(entry).toHaveCount(0);
    await page.locator('[data-key="save-open"]').click();
    await expect(panel.getByRole('heading', { name: `examples/cases/${name}.json removed` })).toBeVisible();
    await expect(panel.getByText('The event this file holds is no longer kept: the save removes the file.', { exact: true })).toBeVisible();
    await page.locator('[data-key="save-confirm"]').click();
    await expect(headState(page, 'Saved 3 files')).toBeVisible();
    expect(await readdir(path.join(ui.dir, 'examples', 'cases', 'github-reviews'))).toEqual([]);
  } finally {
    expect(await again.stop()).toBe('exit 0');
  }
});

test('an event of your own that no trigger takes says so before it is kept, and is kept with a neutral mark, listed once', async ({ page }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  const form = await ownForm(page);
  await form.getByRole('button', { name: 'Copy this event to edit' }).click();
  const body = form.getByLabel('The body');
  await body.fill((await body.inputValue()).replace('"action":"opened"', '"action":"closed"'));
  await form.getByRole('button', { name: 'Try it', exact: true }).click();
  await expect(page.getByRole('region', { name: 'Report of your event' }).locator('.outcome')).toHaveText('Outcome: unmatched');

  // Keep says what it will record, that the event starts no run first, and its button says so too.
  const keep = page.getByRole('form', { name: 'Keep it as an example event' });
  const noRun = 'This event does not start a run.';
  const keptAs = 'It will be kept as: your webhook event, which no trigger matches.';
  await expect(keep.getByText(noRun, { exact: true })).toBeVisible();
  await expect(keep.getByText(keptAs, { exact: true })).toBeVisible();
  await expect(keep.getByRole('button', { name: 'Keep this event' })).toHaveCount(0);
  const button = keep.getByRole('button', { name: 'Keep it as an event that should not start a run' });
  await expect(button).toHaveAccessibleDescription(noRun + ' ' + keptAs);
  await keep.getByLabel('What is this event?').fill('a pull request closed');
  await button.click();

  // Kept, it is listed once, as the kept event, chosen and with the focus; its mark is neutral, with no check, and so is its expectation.
  const name = 'github-reviews/a-pull-request-closed';
  const entry = page.locator(`[data-key="event:${name}"]`);
  await expect(entry).toContainText('a pull request closed, which no trigger matches · kept in examples/');
  await expect(page.locator('[data-key="event:own"]')).toHaveCount(0);
  await expect(entry).toHaveAttribute('aria-expanded', 'true');
  await expect(entry).toBeFocused();
  const mark = entry.locator('.pill');
  await expect(mark).toHaveText('unmatched, no trigger, as kept');
  await expect(mark).toHaveClass(/\bneutral\b/);
  await expect(mark).not.toHaveClass(/\bok\b/);
  const report = page.getByRole('region', { name: 'Report of ' + name });
  const expectation = report.locator('.expect');
  await expect(expectation).toHaveText(/^As your kept event expects: unmatched.*\. It starts no run: no trigger, as kept\.$/);
  await expect(expectation).toHaveClass(/\bneutral\b/);
  await expect(headState(page, 'No problem, 4 example events as expected')).toBeVisible();
  // The form of an event of one's own is empty, and the event kept is the one Copy this event to edit copies.
  await expect(body).toHaveValue('');
  await expect(form.getByLabel('Headers, one "Name: value" a line')).toHaveValue('');
  await expect(keep).toBeHidden();
  await expect(form.getByRole('button', { name: 'Copy this event to edit' })).toHaveAccessibleDescription(name + ' Fills Headers and Body below. ' +
    'Nothing runs until you press Try it.');
  // Its way ends at the Binding, marked as kept, not as expected.
  await expect(routeOf(page)).toHaveAccessibleName('The way of ' + name);
  expect((await stopsOf(page))[2]).toBe('Open Binding github-reviews, 2 triggers did not match (it ended here, as kept), no problem');
  expect(await endOf(page)).toEqual({ end: 1, tone: 'neutral', reached: 2, beyond: 1 });

  // Once a trigger takes it, it no longer comes out as kept: red, as any miss.
  await actionOf(page).fill('^(opened|closed)$');
  await expect(headState(page, '1 of 4 example events not as expected')).toBeVisible();
  await expect(mark).toHaveClass(/\bbad\b/);
  await expect(mark).not.toHaveClass(/\bneutral\b/);
  await expect(mark).toHaveText(/not as expected$/);
  await expect(report.getByText('Not as your kept event expects:', { exact: true })).toBeVisible();
  expect(await endOf(page)).toEqual({ end: 2, tone: 'bad', reached: 3, beyond: 0 });
});

test('an event of your own that a trigger takes says what it will be kept as, and is kept with the green mark', async ({ page }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  const form = await ownForm(page);
  await form.getByRole('button', { name: 'Copy this event to edit' }).click();
  await form.getByRole('button', { name: 'Try it', exact: true }).click();
  const keep = page.getByRole('form', { name: 'Keep it as an example event' });
  const keptAs = 'It will be kept as: your webhook event, which trigger 0 matches.';
  await expect(keep.getByText(keptAs, { exact: true })).toBeVisible();
  await expect(keep.getByText('This event does not start a run.', { exact: true })).toBeHidden();
  const button = keep.getByRole('button', { name: 'Keep this event' });
  await expect(button).toHaveAccessibleDescription(keptAs);
  await keep.getByLabel('What is this event?').fill('a pull request opened by hand');
  await button.click();
  const entry = page.locator('[data-key="event:github-reviews/a-pull-request-opened-by-hand"]');
  const mark = entry.locator('.pill');
  await expect(mark).toHaveText('matched by trigger 0, as expected');
  await expect(mark).toHaveClass(/\bok\b/);
  await expect(page.locator('[data-key="event:own"]')).toHaveCount(0);
});

test('a trigger moved up takes its place in the YAML, the route and a kept event, with what the form kept of it and the focus', async ({ page }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  // A pull request opened, kept: trigger 0 matches it.
  const form = await ownForm(page);
  await form.getByRole('button', { name: 'Copy this event to edit' }).click();
  await form.getByRole('button', { name: 'Try it', exact: true }).click();
  const keep = page.getByRole('form', { name: 'Keep it as an example event' });
  await keep.getByLabel('What is this event?').fill('a pull request opened by hand');
  await keep.getByRole('button', { name: 'Keep this event' }).click();
  const name = 'github-reviews/a-pull-request-opened-by-hand';
  const entry = page.locator(`[data-key="event:${name}"]`);
  await expect(entry).toContainText('a pull request opened by hand, which trigger 0 matches');
  await expect(headState(page, 'No problem, 4 example events as expected')).toBeVisible();

  // The first trigger closed and the second open, with a rule typed in its add row: the second moves up.
  const c = triggerControls(page, 'github-reviews');
  const binding = bindingForm(page, 'github-reviews');
  await c.heads.nth(0).click();
  await c.heads.nth(1).click();
  await expect(c.heads.nth(0)).toHaveAttribute('aria-expanded', 'false');
  await expect(binding.getByRole('button', { name: 'Move trigger 0 up' })).toHaveCount(0);
  await expect(binding.getByRole('button', { name: 'Move trigger 1 down' })).toHaveCount(0);
  const patternOf = (i: number) => binding.locator('.trigger').nth(i).getByRole('group', { name: 'Add a rule to match' }).getByLabel('Pattern');
  const pattern = patternOf(1);
  await pattern.fill('^typed$');
  await binding.getByRole('button', { name: 'Move trigger 1 up' }).click();

  // The comment trigger is trigger 0 now, open, with the rule typed in its add row, and the focus on its head; the other is closed.
  await expect(c.heads.nth(0)).toBeFocused();
  await expect(c.heads.nth(0)).toHaveAttribute('aria-expanded', 'true');
  await expect(c.heads.nth(1)).toHaveAttribute('aria-expanded', 'false');
  await expect(c.heads.nth(0)).toContainText('4 match rules');
  await expect(patternOf(0)).toHaveValue('^typed$');
  // The kept event follows its trigger and holds, and so do the recipe's, which are kept events too.
  await expect(entry).toContainText('a pull request opened by hand, which trigger 1 matches');
  await expect(headState(page, 'No problem, 4 example events as expected')).toBeVisible();
  // Chosen since it was kept, in place of the event of one's own.
  await expect(entry).toHaveAttribute('aria-expanded', 'true');
  await expect(routeOf(page)).toHaveAccessibleName('The way of ' + name);
  expect((await stopsOf(page))[2]).toBe('Open Binding github-reviews, trigger 1 matches it, no problem');
  await expect(page.getByRole('region', { name: 'Report of ' + name }).getByText(/^As your kept event expects: matched/)).toBeVisible();
  // The YAML has the two triggers swapped.
  await bindingView(page, 'YAML');
  const text = await yamlOf(page, 'binding.yaml').inputValue();
  expect(text.indexOf("event: '^(issue_comment|pull_request_review_comment)$'")).toBeLessThan(text.indexOf("match: {event: '^pull_request$'"));
  expect(text.indexOf('# an issue_comment on a plain issue has no pull request URL')).toBeLessThan(text.indexOf("match: {event: '^pull_request$'"));

  // Moved back down, it is trigger 1 again, with the focus on its head, and the kept events hold.
  await bindingView(page, 'Form');
  await binding.getByRole('button', { name: 'Move trigger 0 down' }).click();
  await expect(c.heads.nth(1)).toBeFocused();
  await expect(c.heads.nth(1)).toContainText('4 match rules');
  await expect(patternOf(1)).toHaveValue('^typed$');
  await expect(headState(page, 'No problem, 4 example events as expected')).toBeVisible();
  await expect(entry).toContainText('a pull request opened by hand, which trigger 0 matches');
});

test("a recipe's example events are kept with it: a trigger moved up takes the comment example along, and a save writes them", async ({ page, ui }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  // The recipe's samples are the set's kept events, each listed once.
  await expect(page.getByRole('heading', { name: 'Your example events' })).toBeVisible();
  for (const name of githubEvents) {
    await expect(page.locator(`[data-key="event:${name}"]`)).toHaveCount(1);
    await expect(page.locator(`[data-key="event:${name}"]`)).toContainText('· kept in examples/');
  }
  const comment = page.locator('[data-key="event:github/issue_comment.mention"]');
  await expect(comment).toContainText('a comment that mentions the agent, which trigger 1 matches');

  // Trigger 1, the comment trigger, moves up: the comment example names trigger 0 and still holds.
  const c = triggerControls(page, 'github-reviews');
  const binding = bindingForm(page, 'github-reviews');
  await c.heads.nth(1).click();
  await binding.getByRole('button', { name: 'Move trigger 1 up' }).click();
  await expect(c.heads.nth(0)).toBeFocused();
  await expect(comment).toContainText('a comment that mentions the agent, which trigger 0 matches · kept in examples/');
  await expect(page.locator('[data-key="event:github/pull_request.opened"]')).toContainText('a pull request opened, which trigger 1 matches');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  await comment.click();
  await expect(page.getByRole('region', { name: 'Report of github/issue_comment.mention' })
    .getByText(/^As your kept event expects: matched, trigger 0,/)).toBeVisible();

  // The save writes them under examples/, with the recipe's files, and warns of nothing.
  await page.locator('[data-key="save-open"]').click();
  const panel = page.getByRole('region', { name: 'Save to the directory' });
  for (const file of githubExampleFiles) {
    await expect(panel.getByRole('heading', { name: `${file} new file` })).toBeVisible();
  }
  await expect(page.locator('[data-key="save-confirm"]')).toHaveText('Save 7 files');
  await expect(panel.getByRole('region', { name: 'Before you save' })).toHaveCount(0);
  await page.locator('[data-key="save-confirm"]').click();
  await expect(headState(page, 'Saved 7 files')).toBeVisible();
  const index = await readFile(path.join(ui.dir, 'examples', 'index.yaml'), 'utf8');
  expect(index).toMatch(/name: github\/issue_comment\.mention\n(?:.*\n)*?\s+trigger: 0\n/);
});

test('in a set with no copy of its recipe\'s examples, Keep what it comes to now keeps a built-in sample that misses', async ({ page }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  // With the copies removed, the set is as one saved before recipes kept their examples: the built-in samples are listed again.
  for (const name of githubEvents) {
    await page.getByRole('button', { name: 'Remove the kept event ' + name }).click();
    await expect(page.locator(`[data-key="event:${name}"]`)).not.toContainText('kept in examples/');
  }
  const comment = page.locator('[data-key="event:github/issue_comment.mention"]');
  await expect(comment).toContainText('a comment that mentions the agent, which trigger 1 matches · expected for this Binding');
  const c = triggerControls(page, 'github-reviews');
  await c.heads.nth(1).click();
  await bindingForm(page, 'github-reviews').getByRole('button', { name: 'Move trigger 1 up' }).click();
  await expect(headState(page, '2 of 3 example events not as expected')).toBeVisible();

  // The built-in comment misses: its report offers to keep what it comes to now, which keeps it as the set's own, and it holds.
  await comment.click();
  const report = page.getByRole('region', { name: 'Report of github/issue_comment.mention' });
  await expect(report.getByText('Not as the example event expects:', { exact: true })).toBeVisible();
  await report.getByRole('button', { name: 'Keep what it comes to now' }).click();
  await expect(headState(page, '1 of 3 example events not as expected')).toBeVisible();
  await expect(comment).toHaveCount(1);
  await expect(comment).toContainText('a comment that mentions the agent, which trigger 0 matches · kept in examples/');
  await expect(report.getByText(/^As your kept event expects: matched, trigger 0,/)).toBeVisible();
});

test('a value typed in a trigger while its move is on its way is not sent, since its path names another trigger now', async ({ page }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  const binding = bindingForm(page, 'github-reviews');
  const c = triggerControls(page, 'github-reviews');
  await c.heads.nth(1).click();
  let release = () => {};
  const held = new Promise<void>((resolve) => (release = resolve));
  await page.route('**/api/change', async (route) => {
    if ((route.request().postData() ?? '').includes('"moveItem"')) {
      await held;
    }
    await route.continue();
  });
  const sent = page.waitForRequest((r) => r.url().endsWith('/api/change') && (r.postData() ?? '').includes('"moveItem"'));
  await binding.getByRole('button', { name: 'Move trigger 1 up' }).click();
  await sent;
  await binding.locator('.trigger').nth(1).getByLabel('Runs a day (0: no cap) maxRunsPerDay', { exact: true }).fill('7');
  release();
  await expect(page.getByRole('alert')).toContainText('A change in the form was not sent: a trigger was moved,');
  await page.unroute('**/api/change');
  await bindingView(page, 'YAML');
  const text = await yamlOf(page, 'binding.yaml').inputValue();
  expect(text).not.toContain('maxRunsPerDay: 7');
  expect(text.indexOf("event: '^(issue_comment|pull_request_review_comment)$'")).toBeLessThan(text.indexOf("match: {event: '^pull_request$'"));
});

test('triggers written as one flow list have no Move buttons, and the form says how to move them', async ({ page }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  await bindingView(page, 'YAML');
  const yaml = yamlOf(page, 'binding.yaml');
  const text = await yaml.inputValue();
  await yaml.fill(text.slice(0, text.indexOf('    triggers:\n')) + "    triggers: [{type: webhookEvent, match: {event: '^ping$'}}, {type: webhookEvent}]\n");
  await bindingView(page, 'Form');
  const binding = bindingForm(page, 'github-reviews');
  await expect(binding.getByText('The form moves no trigger of this Binding: write the list one item per line to move its items.', { exact: true })).toBeVisible();
  await expect(binding.getByRole('button', { name: /^Move trigger/ })).toHaveCount(0);
  await expect(binding.getByRole('button', { name: 'Remove trigger 0' })).toBeVisible();
});

test('Copy this event to edit asks before it replaces what the form holds, and Escape and Keep what I typed keep it', async ({ page }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  const form = await ownForm(page);
  const body = form.getByLabel('The body');
  await body.fill('{"typed": true}');
  const start = form.getByRole('button', { name: 'Copy this event to edit' });
  await start.click();
  const q = replaceOwn(page);
  await expect(q).toContainText('github/pull_request.opened takes the place of the kind, headers and body in the form. What you typed is not kept.');
  await expect(q.getByRole('button', { name: 'Keep what I typed' })).toBeFocused();
  await page.keyboard.press('Escape');
  await expect(q).toHaveCount(0);
  await expect(start).toBeFocused();
  await expect(body).toHaveValue('{"typed": true}');
  await start.click();
  await q.getByRole('button', { name: 'Keep what I typed' }).click();
  await expect(body).toHaveValue('{"typed": true}');
  await start.click();
  await q.getByRole('button', { name: 'Replace with this event' }).click();
  await expect(q).toHaveCount(0);
  await expect(body).toHaveValue(/"action": ?"opened"/);
  // Once the form holds the event, starting from it again asks nothing.
  await start.click();
  await expect(q).toHaveCount(0);
});

test('on a Slack set, Copy this event to edit fills a message case, and the form lists nothing the connection reads', async ({ page }) => {
  await openRecipe(page, 'custom-bot-trigger');
  await expect(headState(page, 'Works with its example events · 3 values to fill')).toBeVisible();
  const form = await ownForm(page);
  await form.getByLabel('Kind').selectOption('webhook');
  await form.getByRole('button', { name: 'Copy this event to edit' }).click();
  await expect(form.getByLabel('Kind')).toHaveValue('case');
  // Beside it, what it fills for a message: the case, as the field under it is called.
  await expect(form.getByRole('button', { name: 'Copy this event to edit' }))
    .toHaveAccessibleDescription('ci/pipeline.failed Fills the case below. Nothing runs until you press Try it.');
  await expect(form.getByLabel('Headers, one "Name: value" a line')).toBeHidden();
  await expect(form.getByLabel('The case')).toBeFocused();
  await expect(form.getByLabel('The case')).toHaveValue(/\S/);
  await expect(form.getByRole('region', { name: 'What the connection reads' })).toHaveCount(0);
  await form.getByRole('button', { name: 'Try it', exact: true }).click();
  // The case carries the example's expectation, which holds.
  await expect(page.getByRole('region', { name: 'Report of your event' }).getByText(/^As the case expects: matched, trigger 0,/)).toBeVisible();
});

// readsOf is what the own-event form says the connection reads: each row of its fields' table, its cells joined by " | ", and then each
// of its other sources, "term: definition".
async function readsOf(reads: Locator): Promise<string[]> {
  return reads.evaluate((section) => [
    ...[...section.querySelectorAll('tbody tr')].map((tr) => [...(tr as HTMLTableRowElement).cells].map((c) => c.textContent).join(' | ')),
    ...[...section.querySelectorAll('dt')].map((dt) => dt.textContent + ': ' + dt.nextElementSibling!.textContent),
  ]);
}

test('the own-event form lists what the webhook connection reads, on its Binding and on the connection', async ({ page }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  const reads = (await ownForm(page)).getByRole('region', { name: 'What the connection reads' });
  await expect(reads.getByRole('table', { name: 'Fields' })).toBeVisible();
  const want = [
    'event | id | header X-GitHub-Event',
    'number | id | /pull_request/number then /issue/number',
    'title | text | /pull_request/title then /issue/title',
    'Channel: /repository/full_name',
    'Actor: /sender/login or /comment/user/login or /review/user/login',
    'Thread: field number after pr-',
    'Delivery ID: header X-GitHub-Delivery',
    'Signature: header X-Hub-Signature-256, not checked here',
  ];
  const got = await readsOf(reads);
  expect(got.filter((r) => want.includes(r)), `the reads, of ${JSON.stringify(got)}`).toEqual(want);
  expect(got.length, 'a row for each of the connection\'s 13 fields, and five sources').toBe(13 + 5);
  await page.locator('[data-key="object:chatconnection.yaml#1"]').click();
  await expect(page.getByRole('heading', { level: 1, name: 'ChatConnection github' })).toBeVisible();
  expect(await readsOf(reads), 'the connection\'s own').toEqual(got);

  // A half-written connection, with no verify and a field with no source, lists what it writes: no signature, and the field's none.
  await objectView(page, 'ChatConnection', 'YAML');
  const yaml = yamlOf(page, 'chatconnection.yaml');
  await yaml.fill((await yaml.inputValue()).replace(/^ {4}verify: .*\n/m, '').replace('{name: comment, from: [/comment/body]}', '{name: comment}'));
  await expect.poll(() => readsOf(reads)).toContain('comment | text | none');
  const half = await readsOf(reads);
  expect(half.filter((r) => r.startsWith('Signature')), `the signature, in ${JSON.stringify(half)}`).toEqual([]);
  expect(half, 'the rest as before').toContain('Delivery ID: header X-GitHub-Delivery');
});

test('the question before Copy this event to edit replaces typed text closes, keeping it, when another tab replaces the set', async ({ page, ui }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  const other = await otherTab(page, 'github-reviews');
  await goHome(other);
  await openRecipe(other, 'webhook-linear'); // the other tab edited nothing: no question
  await expect(other.getByRole('heading', { level: 1, name: 'Binding linear-plans' })).toBeVisible();
  const form = await ownForm(page);
  await form.getByLabel('The body').fill('{"typed": true}');
  // An edit of the old set, sent after the pause while the question is open, is answered with the other tab's set.
  await bindingForm(page, 'github-reviews').getByRole('textbox', { name: 'Channel', exact: true }).fill('acme/gadgets');
  await form.getByRole('button', { name: 'Copy this event to edit' }).click();
  await expect(replaceOwn(page)).toBeVisible();
  await expect(page.getByRole('alert')).toContainText('The set was replaced in another tab');
  await expect(replaceOwn(page)).toHaveCount(0);
  await expect(page.getByRole('heading', { level: 1, name: 'Binding linear-plans' })).toBeVisible();
  await allowRefusal(ui.problems, 409, '/api/change');
});

test("the form's Channel says where the connection takes the channel from", async ({ page }) => {
  await openRecipe(page, 'webhook-linear');
  await expect(page.getByRole('heading', { level: 1, name: 'Binding linear-plans' })).toBeVisible();
  const channel = bindingForm(page, 'linear-plans').getByRole('textbox', { name: 'Channel', exact: true });
  await expect(channel).toHaveAccessibleDescription('The connection reads it from the event\'s body: /data/team/key then /data/issue/team/key, the first it has.');
  await goHome(page);
  await openRecipe(page, 'custom-bot-trigger');
  const slack = bindingForm(page, 'ci-failures').getByRole('textbox', { name: 'Channel', exact: true });
  await expect(slack).toHaveAccessibleDescription(/^To fill: the channel's ID\. Use the channel's ID, such as C0123456789/);
});

test('a fold of the report that the person opened stays open, with the focus on it, over a check', async ({ page }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  const report = page.getByRole('region', { name: 'Report of github/pull_request.opened' });
  const fold = report.getByRole('button', { name: /^What the connection read \(\d+ fields\)$/ });
  await expect(fold).toHaveAttribute('aria-expanded', 'false');
  await expect(report.getByRole('table')).toHaveCount(0);
  await fold.click();
  await expect(fold).toHaveAttribute('aria-expanded', 'true');
  await expect(report.getByRole('table')).toBeVisible();
  // An edit made while the focus stays on the fold: every check draws the pane anew.
  await fold.focus();
  await actionOf(page).evaluate((node: HTMLInputElement) => {
    node.value = '^closed$';
    node.dispatchEvent(new Event('input', { bubbles: true }));
  });
  await expect(headState(page, '2 of 3 example events not as expected')).toBeVisible();
  await expect(report.getByRole('button', { name: /^trigger 0: match action / })).toBeVisible();
  await expect(fold).toHaveAttribute('aria-expanded', 'true');
  await expect(fold).toBeFocused();
  await expect(report.getByRole('table')).toBeVisible();
});

// excludeOf is the pattern of trigger 0's exclude rule on draft, in the form of the webhook-github recipe's Binding: an edit of
// it changes no event's result.
function excludeOf(page: Page) {
  return page.locator('[data-key="form:binding.yaml#1|exclude|spec.chat.triggers[0].exclude.draft"]');
}

test("the event's text and the first turn's box keep the focus, and the turn its scroll, over a check", async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 900 });
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  const report = page.getByRole('region', { name: 'Report of github/pull_request.opened' });
  await report.getByRole('button', { name: 'Show the event' }).click();
  // The event's text is as tall as it is, and does not scroll; the first turn's box is capped, and does.
  const boxes = [['the event', report.getByRole('region', { name: 'The event' }), 0], ['the first turn', report.getByRole('region', { name: 'First turn' }), 30]] as const;
  let pattern = '^true$';
  for (const [what, box, scroll] of boxes) {
    await box.focus();
    await box.evaluate((node, top) => {
      node.scrollTop = top;
      node.setAttribute('data-test-drawn', 'before');
    }, scroll);
    expect(await box.evaluate((node) => node.scrollTop), `${what} scrolled`).toBe(scroll);
    pattern = pattern === '^true$' ? '^(true)$' : '^true$';
    await excludeOf(page).evaluate((node: HTMLInputElement, value) => {
      node.value = value;
      node.dispatchEvent(new Event('input', { bubbles: true }));
    }, pattern);
    // The check draws the report anew: the box is another element, which has the focus and the scroll of the one before.
    await expect(box, `${what} drawn anew`).not.toHaveAttribute('data-test-drawn', 'before', { timeout: 10_000 });
    await expect(box, what).toBeFocused();
    expect(await box.evaluate((node) => node.scrollTop), `${what}'s scroll`).toBe(scroll);
  }
});

test('the status line announces each check, and is hidden from the eye only', async ({ page }) => {
  await openRecipe(page, 'webhook-github');
  const status = page.getByRole('status').filter({ hasText: /^Checked: / }); // in the accessibility tree, not only in the page
  await expect(status).toHaveText('Checked: No problem, 3 example events as expected.');
  await expect(status).toHaveAttribute('aria-live', 'polite');
  const look = await status.evaluate((node) => {
    const s = getComputedStyle(node);
    const r = node.getBoundingClientRect();
    return { display: s.display, visibility: s.visibility, clip: s.clipPath, width: r.width, height: r.height };
  });
  expect(look).toEqual({ display: 'block', visibility: 'visible', clip: 'inset(50%)', width: 1, height: 1 });
  await actionOf(page).fill('^closed$');
  await expect(status).toHaveText('Checked: 2 of 3 example events not as expected.');
});

test("a YAML error's message is said once, at the editor, and the events pane says No result", async ({ page }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  await bindingView(page, 'YAML');
  const yaml = yamlOf(page, 'binding.yaml');
  await yaml.fill((await yaml.inputValue()) + 'spec: [\n');
  await expect(headState(page, 'No result: 1 problem stops the files loading')).toBeVisible();
  // The problem at the editor: its object, its place, then its message, which says near which line the YAML does not parse, the
  // line the gutter marks, in the parser's words.
  const problem = page.locator('[data-key="problem:0"]');
  await expect(problem.locator('.problem-object')).toHaveText('Binding github-reviews');
  const message = (await problem.locator('.problem-message').textContent())!;
  const near = /^The YAML does not parse near line (\d+): \S/.exec(message);
  expect(near, `the message "${message}"`).not.toBeNull();
  expect(message, 'the loader\'s lines, which count from the document').not.toMatch(/document starting|yaml: line/);
  const text = await yaml.inputValue();
  await yaml.evaluate((node, top) => { node.scrollTop = top; }, (Number(near![1]) - 1) * 20);
  await expect(gutterMark(page, Number(near![1]))).toHaveClass(/\bmarked\b/);
  expect(Number(near![1]), 'a line of the file').toBeLessThanOrEqual(text.split('\n').length);
  const shown = await page.evaluate(() => document.body.innerText);
  expect(shown.split(message).length - 1, `how many times the page shows "${message}"`).toBe(1);
  const noResult = page.getByRole('group', { name: 'No result' });
  await expect(noResult).toContainText('The files do not load, so no event runs until the problem is fixed.');
  await noResult.getByRole('button', { name: 'Show the problem' }).click();
  await expect(yaml).toBeFocused();
});

// Each problem and warning in the list names its object, its kind and name, first, then its place and its message, and reads as a
// link: the object's name is underlined, and the item changes under the pointer. Choosing one opens its object at its line.
test('a problem or a warning names its object, then its place and its message, and reads as a link to it', async ({ page }) => {
  await addThree(page);
  await expect(headState(page, '1 warning, 2 values to fill')).toBeVisible();
  await page.locator('[data-key="object:agentbackend-agent.yaml#1"]').click();
  await expect(page.getByRole('heading', { level: 1, name: 'AgentBackend agent' })).toBeVisible();
  const items = page.locator('[data-key^="warning:"]');
  await expect(items.locator('.problem-object')).toHaveText(['Binding github']);
  await expect(items.first()).toHaveAccessibleName(
    /^Warning: Binding github binding-github\.yaml:\d+ spec\.chat\.triggers\[0\]\.match has no rule, /);
  // A warning's reason is the engine's, for the header to count: the list does not show it.
  await expect(items.first()).not.toContainText('(catchAll)');
  // The list is filled again on every draw, and an item found before a draw is detached, with an empty style: read it until it
  // holds one.
  await expect(items.first().locator('.problem-object')).toHaveCSS('text-decoration-line', 'underline');
  const look = () => items.first().evaluate((n) => getComputedStyle(n).borderColor + ' | ' + getComputedStyle(n).backgroundColor);
  let before = '';
  await expect.poll(async () => (before = await look()), 'the warning drawn').not.toBe(' | ');
  await items.first().hover();
  await expect.poll(look, 'the warning under the pointer').not.toBe(before);
  await items.first().click();
  await expect(page.getByRole('heading', { level: 1, name: 'Binding github' })).toBeVisible();

  // A problem names its object as a warning does.
  await page.locator('[data-key="object:agentbackend-agent.yaml#1"]').click();
  const yaml = yamlOf(page, 'agentbackend-agent.yaml');
  await yaml.fill((await yaml.inputValue()).replace('dialect: a2a', 'dialect: nope'));
  await expect(page.locator('[data-key="problem:0"] .problem-object')).toHaveText('AgentBackend agent');
  await expect(page.locator('[data-key="problem:0"]')).toHaveAccessibleName(/^AgentBackend agent agentbackend-agent\.yaml:\d+ spec\.dialect /);
});

// The objects in the route band, and in the band with no route, are buttons named "Open <kind> <name>" and what the stop says, with a
// hover a person can see at every width: at 1100px and wider the button's ground changes, and under it the box of its words takes
// the ring.
test('each object of the band is a button that says it opens the object, with a hover seen at every width', async ({ page }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  const nav = page.getByRole('navigation', { name: 'Objects' });
  for (const width of [1440, 1100, 1099, 900, 719, 375]) {
    await page.setViewportSize({ width, height: 900 });
    for (const key of ['chatconnection.yaml#1', 'agentbackend.yaml#1']) {
      const button = nav.locator(`[data-key="object:${key}"]`);
      const words = button.locator('.object-text');
      const look = () => Promise.all([button, words].map((l) => l.evaluate((n) => {
        const s = getComputedStyle(n);
        return [s.backgroundColor, s.boxShadow, s.textDecorationLine].join(' | ');
      })));
      await page.mouse.move(0, 0);
      // The band is filled again on every draw, and a button found before a draw is detached, with an empty style: read it until
      // it holds one.
      let before: string[] = [];
      await expect.poll(async () => (before = await look()).some((v) => v.startsWith(' | ')), `${key} drawn at ${width}px`).toBe(false);
      await button.hover();
      await expect.poll(look, `${key} hovered at ${width}px`).not.toEqual(before);
      if (width < 1100) {
        await expect(words, `the ring round ${key}'s words at ${width}px`).not.toHaveCSS('box-shadow', before[1].split(' | ')[1]);
        await expect(button, `no ring round ${key}'s button at ${width}px`).toHaveCSS('box-shadow', 'none');
      }
      await expect(button.locator('.object-name'), `${key}'s name hovered at ${width}px`).toHaveCSS('text-decoration-line', 'underline');
    }
  }
  await page.setViewportSize({ width: 1440, height: 900 });
  await expect(routeOf(page).getByRole('button', { name: 'Open ChatConnection github, read 13 fields, no problem', exact: true })).toBeVisible();
  // With no route, each object is still a button that says it opens the object.
  await bindingView(page, 'YAML');
  const yaml = yamlOf(page, 'binding.yaml');
  await yaml.fill((await yaml.inputValue()) + 'spec: [\n');
  await expect(nav.getByText('No route: the files do not load.', { exact: true })).toBeVisible();
  await expect(nav.getByRole('button', { name: /^Open / })).toHaveText([/ChatConnection/, /Binding/, /AgentBackend/]);
  await expect(nav.getByRole('button', { name: 'Open AgentBackend github-agent, no problem', exact: true })).toBeVisible();
});

// An object with a twin of its kind and name says, in its button's name, what tells it apart: here its namespace, on the route and
// off it.
test("an object's button names what tells it apart from a twin of its kind and name", async ({ page }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  const recipe = path.resolve(__dirname, '..', '..', 'examples', 'recipes', 'webhook-github', 'kourier');
  const twin = (await readFile(path.join(recipe, 'agentbackend.yaml'), 'utf8')).replace('namespace: acme-webhooks', 'namespace: other');
  await bindingView(page, 'YAML');
  const yaml = yamlOf(page, 'binding.yaml');
  await yaml.fill((await yaml.inputValue()) + '\n---\n' + twin);
  const nav = page.getByRole('navigation', { name: 'Objects' });
  await expect(nav.locator('[data-key="object:binding.yaml#2"]')).toHaveAttribute('aria-label', 'Open AgentBackend github-agent (other), unused');
  await expect(routeOf(page).locator('[data-key="object:agentbackend.yaml#1"]')).toHaveAttribute('aria-label',
    /^Open AgentBackend github-agent \(acme-webhooks\), /);
});

// While the files do not load, Try it is disabled and says why, which a screen reader hears as its description, and an event of
// the person's own is not sent, however the form is submitted; once they load, it is enabled and runs.
test('while the files do not load, Try it is disabled and says why, and an event of your own is not sent', async ({ page }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  const form = await ownForm(page);
  const tryIt = form.getByRole('button', { name: 'Try it', exact: true });
  const why = 'The files do not load: fix the problem first';
  await expect(tryIt).toBeEnabled();
  await expect(form.getByText(why, { exact: true })).toBeHidden();
  let sent = 0;
  page.on('request', (r) => {
    if (new URL(r.url()).pathname === '/api/event') {
      sent++;
    }
  });
  await bindingView(page, 'YAML');
  const yaml = yamlOf(page, 'binding.yaml');
  const text = await yaml.inputValue();
  await yaml.fill(text + 'spec: [\n');
  await expect(headState(page, 'No result: 1 problem stops the files loading')).toBeVisible();
  await expect(tryIt).toBeDisabled();
  await expect(form.getByText(why, { exact: true })).toBeVisible();
  await expect(tryIt).toHaveAccessibleDescription(why);
  await form.getByLabel('Headers, one "Name: value" a line').fill('X-GitHub-Event: ping');
  await form.getByLabel('The body').fill('{}');
  await form.evaluate((f) => (f as HTMLFormElement).requestSubmit());
  // The text put back is the next request: an event of the person's own, had it been taken, would have gone before it.
  await yaml.fill(text);
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  expect(sent, 'events sent while the files did not load').toBe(0);
  await expect(tryIt).toBeEnabled();
  await expect(tryIt).not.toHaveAttribute('aria-describedby', /./);
  await expect(form.getByText(why, { exact: true })).toBeHidden();
  await tryIt.click();
  await expect(page.getByRole('region', { name: 'Report of your event' })).toBeVisible();
  expect(sent).toBe(1);
});

// The header counts the placeholders left to fill among the warnings, in amber; once none is left, it says the other warnings and
// no problem.
test('the header counts the values left to fill apart from the other warnings, and once they are filled says the other warnings and no problem', async ({ page }) => {
  await addThree(page);
  await expect(headState(page, '1 warning, 2 values to fill')).toHaveClass(/\bpill warn\b/);
  await bindingForm(page, 'github').getByRole('textbox', { name: 'Channel' }).fill('acme/widgets');
  await expect(headState(page, '1 warning, 1 value to fill')).toHaveClass(/\bpill warn\b/);
  await page.locator('[data-key="object:agentbackend-agent.yaml#1"]').click();
  const yaml = yamlOf(page, 'agentbackend-agent.yaml');
  await yaml.fill((await yaml.inputValue()).replace('http://REPLACE-ME.', 'http://'));
  // The trigger with no rule is left: a warning, and no placeholder.
  await expect(headState(page, '1 warning, no problem')).toHaveClass(/\bpill warn\b/);
});

// routeOf is the route under the header: the list of its stops, named for the event whose way it draws, or for its Binding.
function routeOf(page: Page) {
  return page.getByRole('navigation', { name: 'Objects' }).getByRole('list', { name: /^The (way|route) of / });
}

// stopsOf is what the route says, stop by stop, as a screen reader reads each: the event, then each object's stop, the button that
// opens it, named "Open <kind> <name>", what it did and how the event ended there, and its state.
async function stopsOf(page: Page): Promise<string[]> {
  return routeOf(page).locator(':scope > li').evaluateAll((items) => items.map((li) => {
    const button = li.querySelector('button.object');
    return (button === null ? li.textContent ?? '' : button.getAttribute('aria-label') ?? '').replace(/\s+/g, ' ').trim();
  }));
}

// endOf is the stop where the event ended: its index, and the tone of its words (ok, bad, or plain with no expectation); the line is
// solid up to it, so the stops up to it are reached and those after it beyond.
async function endOf(page: Page): Promise<{ end: number; tone: string; reached: number; beyond: number }> {
  return routeOf(page).evaluate((ol) => {
    const stops = [...ol.querySelectorAll(':scope > li:not(.event-stop)')];
    const end = stops.findIndex((li) => li.classList.contains('end'));
    const says = end < 0 ? null : stops[end].querySelector('.stop-says.end');
    const tone = says === null ? '' : ['ok', 'bad', 'neutral'].find((t) => says.classList.contains(t)) ?? 'plain';
    const count = (c: string) => stops.filter((li) => li.classList.contains(c)).length;
    return { end, tone, reached: count('reached'), beyond: count('beyond') };
  });
}

test('the route says what each stop did with the event shown, and marks only where it ended, by the expectation', async ({ page }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  await expect(routeOf(page)).toHaveAccessibleName('The way of github/pull_request.opened');
  // The band's heading says what the route is.
  await expect(page.getByRole('navigation', { name: 'Objects' }).getByRole('heading', { level: 2, name: 'Where the event goes' })).toBeVisible();
  expect(await stopsOf(page)).toEqual([
    'Example event github/pull_request.opened',
    'Open ChatConnection github, read 13 fields, no problem',
    'Open Binding github-reviews, trigger 0 matches it, no problem',
    'Open AgentBackend github-agent, would get the first turn (it ended here, as expected), no problem',
  ]);
  expect(await endOf(page)).toEqual({ end: 2, tone: 'ok', reached: 3, beyond: 0 });
  // A screen reader has a list of four stops, each object's stop a button named by what it says, the open one current.
  await expect(routeOf(page).getByRole('listitem')).toHaveCount(4);
  const agent = routeOf(page).getByRole('button', { name: 'Open AgentBackend github-agent, would get the first turn (it ended here, as expected), no problem', exact: true });
  await expect(agent).toBeVisible();
  await expect(routeOf(page).getByRole('button', { name: /^Open Binding github-reviews, / })).toHaveAttribute('aria-current', 'true');

  // Missed: two triggers did not match it at the Binding, and the agent is not called.
  await actionOf(page).fill('^closed$');
  await expect(headState(page, '2 of 3 example events not as expected')).toBeVisible();
  expect((await stopsOf(page)).slice(2)).toEqual([
    'Open Binding github-reviews, 2 triggers did not match (it ended here, not as expected), no problem',
    'Open AgentBackend github-agent, not called, no problem',
  ]);
  expect(await endOf(page)).toEqual({ end: 1, tone: 'bad', reached: 2, beyond: 1 });

  // Excluded, as kept: the draft, which the exclude turns away, a kept event that starts no run, whose end is neutral.
  await actionOf(page).fill('^(opened|reopened|synchronize|ready_for_review)$');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  await page.locator('[data-key="event:github/pull_request.draft"]').click();
  await expect(routeOf(page)).toHaveAccessibleName('The way of github/pull_request.draft');
  expect((await stopsOf(page)).slice(2)).toEqual([
    'Open Binding github-reviews, excluded: 2 triggers did not take it (it ended here, as kept), no problem',
    'Open AgentBackend github-agent, not called, no problem',
  ]);
  expect(await endOf(page)).toEqual({ end: 1, tone: 'neutral', reached: 2, beyond: 1 });

  // An event of the person's own, which has no expectation: the end is neutral. One the connection drops ends at the connection.
  await tryOwn(page, 'webhook', '{"action":"opened"}', 'X-GitHub-Event: pull_request');
  await expect(routeOf(page)).toHaveAccessibleName('The way of your event');
  expect(await stopsOf(page)).toEqual([
    'Your event tried on this page',
    'Open ChatConnection github, dropped: no channel in it (it ended here), no problem',
    'Open Binding github-reviews, no problem',
    'Open AgentBackend github-agent, not called, no problem',
  ]);
  expect(await endOf(page)).toEqual({ end: 0, tone: 'plain', reached: 1, beyond: 2 });

  // One of another channel ends at the Binding, which no trigger of saw it.
  await page.getByLabel('The body').fill(
    '{"action":"opened","repository":{"full_name":"acme/other"},"sender":{"login":"octocat"},"pull_request":{"number":7,"draft":false}}');
  await page.getByRole('button', { name: 'Try it', exact: true }).click();
  await expect(routeOf(page).getByRole('button', { name: /^Open Binding github-reviews, an event of another channel/ })).toBeVisible();
  expect(await endOf(page)).toEqual({ end: 1, tone: 'plain', reached: 2, beyond: 1 });
});

test("a Slack set's route says the adapter handed the message on, and a bot no trigger names sends the person to the triggers", async ({ page }) => {
  await openRecipe(page, 'custom-bot-trigger');
  await expect(headState(page, 'Works with its example events · 3 values to fill')).toBeVisible();
  expect(await stopsOf(page)).toEqual([
    'Example event ci/pipeline.failed',
    'Open ChatConnection slack, handed the message on, no problem',
    // The recipe's values to fill: the channel and the sender's bot ID in the Binding, the URL in the backend.
    'Open Binding ci-failures, trigger 0 matches it, 2 values to fill',
    'Open AgentBackend ci-agents, would get the first turn (it ended here, as expected), 1 value to fill',
  ]);
  await tryOwn(page, 'slackJSON', '{"type":"message","subtype":"bot_message","bot_id":"B0OTHER","text":"hello","ts":"1700000000.000200"}');
  await expect(routeOf(page)).toHaveAccessibleName('The way of your event');
  expect((await stopsOf(page))[1]).toBe('Open ChatConnection slack, dropped: no trigger names this bot (it ended here), no problem');
  expect(await endOf(page)).toEqual({ end: 0, tone: 'plain', reached: 1, beyond: 2 });
});

test('while the files do not load there is no route, the page says so, and every object is still a button', async ({ page }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  await bindingView(page, 'YAML');
  const yaml = yamlOf(page, 'binding.yaml');
  await yaml.fill((await yaml.inputValue()) + 'spec: [\n');
  await expect(headState(page, 'No result: 1 problem stops the files loading')).toBeVisible();
  const nav = page.getByRole('navigation', { name: 'Objects' });
  await expect(routeOf(page)).toHaveCount(0);
  await expect(nav.getByRole('heading', { level: 2, name: 'Where the event goes' })).toBeVisible();
  await expect(nav.getByText('No route: the files do not load.', { exact: true })).toBeVisible();
  await expect(nav.locator('[data-key^="object:"]')).toHaveCount(3);
  await nav.locator('[data-key="object:chatconnection.yaml#1"]').click();
  await expect(page.getByRole('heading', { level: 1, name: /^ChatConnection github/ })).toBeVisible();
});

test("each stop opens its object and keeps the focus, and with a connection open the route stays on the Binding with no verdict", async ({ page }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  const stop = (key: string) => routeOf(page).locator(`[data-key="object:${key}"]`);
  await expect(stop('binding.yaml#1')).toHaveAttribute('aria-current', 'true');
  await stop('chatconnection.yaml#1').click();
  await expect(page.getByRole('heading', { level: 1, name: /^ChatConnection github/ })).toBeVisible();
  await expect(stop('chatconnection.yaml#1')).toBeFocused();
  await expect(stop('chatconnection.yaml#1')).toHaveAttribute('aria-current', 'true');
  await expect(stop('binding.yaml#1')).not.toHaveAttribute('aria-current', /.*/);
  // The route is the last Binding's, with no event on it: nothing is reached, no stop says anything, and the event's stop sends the
  // person to the Binding.
  await expect(routeOf(page)).toHaveAccessibleName('The route of Binding github-reviews');
  expect(await stopsOf(page)).toEqual([
    'Open the Binding to see an event on it',
    'Open ChatConnection github, no problem',
    'Open Binding github-reviews, no problem',
    'Open AgentBackend github-agent, no problem',
  ]);
  expect(await endOf(page)).toEqual({ end: -1, tone: '', reached: 0, beyond: 0 });
  await stop('agentbackend.yaml#1').focus();
  await page.keyboard.press('Enter');
  await expect(page.getByRole('heading', { level: 1, name: /^AgentBackend github-agent/ })).toBeVisible();
  await expect(stop('agentbackend.yaml#1')).toBeFocused();
  expect((await stopsOf(page))[0]).toBe('Open the Binding to see an event on it');
  await page.keyboard.press('Shift+Tab');
  await expect(stop('binding.yaml#1')).toBeFocused();
  await page.keyboard.press('Enter');
  await expect(page.getByRole('heading', { level: 1, name: /^Binding github-reviews/ })).toBeVisible();
  await expect(stop('binding.yaml#1')).toBeFocused();
  await expect(routeOf(page)).toHaveAccessibleName('The way of github/pull_request.opened');
});

// stopKeysOf is the place of each object on the route, in its order: "<file>#<document>".
async function stopKeysOf(page: Page): Promise<string[]> {
  return routeOf(page).locator('button.object').evaluateAll((buttons) => buttons.map((b) => (b as HTMLElement).dataset.key!.replace(/^object:/, '')));
}

test("the route follows an edit of its Binding made in another object's YAML", async ({ page }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  // A second backend, in the Binding's file: opened, its YAML view is that file, the Binding's document included.
  const recipe = path.resolve(__dirname, '..', '..', 'examples', 'recipes', 'webhook-github', 'kourier');
  const other = (await readFile(path.join(recipe, 'agentbackend.yaml'), 'utf8')).replace('name: github-agent', 'name: other-agent');
  await bindingView(page, 'YAML');
  const yaml = yamlOf(page, 'binding.yaml');
  await yaml.fill((await yaml.inputValue()) + '\n---\n' + other);
  const nav = page.getByRole('navigation', { name: 'Objects' });
  await nav.locator('[data-key="object:binding.yaml#2"]').click();
  await expect(page.getByRole('heading', { level: 1, name: /^AgentBackend other-agent/ })).toBeVisible();
  expect(await stopKeysOf(page)).toEqual(['chatconnection.yaml#1', 'binding.yaml#1', 'agentbackend.yaml#1']);
  // With the backend open, the Binding is edited to name it: the route is the Binding's as it is now.
  await yaml.fill((await yaml.inputValue()).replace('backendRef: {name: github-agent}', 'backendRef: {name: other-agent}'));
  await expect.poll(() => stopKeysOf(page), 'the route after the edit').toEqual(['chatconnection.yaml#1', 'binding.yaml#1', 'binding.yaml#2']);
  expect((await stopsOf(page))[3]).toBe('Open AgentBackend other-agent, no problem');
  await expect(nav.locator('.object-list [data-key="object:agentbackend.yaml#1"]')).toBeVisible();
});

test('a Binding opened draws its own route at once, with no event on it until its State comes', async ({ page }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  await twelveObjects(page);
  await expect(routeOf(page)).toHaveAccessibleName('The way of github/pull_request.opened');
  // The State of the Binding of acme-a is held until the route has been looked at.
  let release = () => {};
  const held = new Promise<void>((done) => { release = done; });
  await page.route((url) => url.pathname === '/api/state' && url.searchParams.get('open') === 'Binding/acme-a/github-reviews', async (route) => {
    await held;
    await route.continue();
  });
  const nav = page.getByRole('navigation', { name: 'Objects' });
  await nav.locator('[data-key="object:binding.yaml#4"]').click();
  await expect(routeOf(page)).toHaveAccessibleName('The route of Binding github-reviews');
  expect(await stopKeysOf(page)).toEqual(['binding.yaml#2', 'binding.yaml#4', 'binding.yaml#3']);
  expect((await stopsOf(page))[0]).toBe('No event shown');
  await expect(routeOf(page).locator('.leg.went')).toHaveCount(0);
  release();
  await expect(page.getByRole('heading', { level: 1, name: /^Binding github-reviews/ })).toBeVisible();
  await expect(page.locator('[data-key^="event:"]').first()).toBeVisible();
  await expect.poll(() => stopKeysOf(page)).toEqual(['binding.yaml#2', 'binding.yaml#4', 'binding.yaml#3']);
});

test('the route stays on a Binding renamed while it is open, and never moves to another Binding that takes its place', async ({ page }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  // binding.yaml: a backend no Binding names, github-reviews, and a second Binding of the same connection and backend.
  const recipe = path.resolve(__dirname, '..', '..', 'examples', 'recipes', 'webhook-github', 'kourier');
  const backend = (await readFile(path.join(recipe, 'agentbackend.yaml'), 'utf8')).replace('name: github-agent', 'name: other-agent');
  await bindingView(page, 'YAML');
  const yaml = yamlOf(page, 'binding.yaml');
  const text = await yaml.inputValue();
  const second = text.replace('name: github-reviews,', 'name: second,').replace(/channel: [^\n]*/, 'channel: acme/other');
  await yaml.fill([backend, text, second].join('\n---\n'));
  const nav = page.getByRole('navigation', { name: 'Objects' });
  await nav.locator('[data-key="object:binding.yaml#2"]').click();
  await expect(page.getByRole('heading', { level: 1, name: /^Binding github-reviews/ })).toBeVisible();
  await expect.poll(() => stopKeysOf(page)).toEqual(['chatconnection.yaml#1', 'binding.yaml#2', 'agentbackend.yaml#1']);
  // Renamed while it is open: the same Binding, by its place, with its route.
  await yaml.fill((await yaml.inputValue()).replace('name: github-reviews,', 'name: renamed-reviews,'));
  await expect(page.getByRole('heading', { level: 1, name: /^Binding renamed-reviews/ })).toBeVisible();
  await expect.poll(() => stopKeysOf(page)).toEqual(['chatconnection.yaml#1', 'binding.yaml#2', 'agentbackend.yaml#1']);
  expect((await stopsOf(page))[2]).toMatch(/^Open Binding renamed-reviews,/);
  // With the backend of the first document open, the Binding's document goes: the second Binding takes its place in the file,
  // and the route is not its.
  await nav.locator('[data-key="object:binding.yaml#1"]').click();
  await expect(page.getByRole('heading', { level: 1, name: /^AgentBackend other-agent/ })).toBeVisible();
  await expect(routeOf(page)).toHaveAccessibleName('The route of Binding renamed-reviews');
  const docs = (await yaml.inputValue()).split('\n---\n');
  await yaml.fill([docs[0], docs[2]].join('\n---\n'));
  await expect(nav.locator('[data-key="object:binding.yaml#2"]')).toContainText('second');
  await expect(routeOf(page)).toHaveCount(0);
  await expect(nav.getByText('Open a Binding to see the way of an event along it.', { exact: true })).toBeVisible();
});

// discsAndBand are, at each of widths, the centres of the route's discs, from the band's left and top, and the height of the band that
// holds the route and the objects not on it.
async function discsAndBand(page: Page, widths: number[]): Promise<{ discs: string; band: number }[]> {
  const out: { discs: string; band: number }[] = [];
  for (const width of widths) {
    await page.setViewportSize({ width, height: 900 });
    out.push(await page.evaluate(() => {
      const band = document.querySelector('.objects-wrap')!.getBoundingClientRect();
      return {
        discs: [...document.querySelectorAll('.route-stops > li .disc')].map((d) => {
          const box = d.getBoundingClientRect();
          return `${Math.round(box.left + box.width / 2 - band.left)}:${Math.round(box.top + box.height / 2 - band.top)}`;
        }).join(' '),
        band: band.height,
      };
    }));
  }
  return out;
}

test('the discs keep their places whatever the event did, and the band its height, with no route too', async ({ page }) => {
  const widths = [1440, 1100, 760];
  const seen: [string, { discs: string; band: number }[]][] = [];
  const note = async (state: string) => seen.push([state, await discsAndBand(page, widths)]);
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  await note('expected');
  await actionOf(page).fill('^closed$');
  await expect(headState(page, '2 of 3 example events not as expected')).toBeVisible();
  await note('missed');
  await actionOf(page).fill('^(opened|reopened|synchronize|ready_for_review)$');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  await page.locator('[data-key="event:github/pull_request.draft"]').click();
  await expect(routeOf(page)).toHaveAccessibleName('The way of github/pull_request.draft');
  await note('excluded');
  await tryOwn(page, 'webhook', '{"action":"opened"}', 'X-GitHub-Event: pull_request');
  await expect(routeOf(page).getByRole('button', { name: /^Open ChatConnection github, dropped: / })).toBeVisible();
  await note('dropped');
  await routeOf(page).locator('[data-key="object:chatconnection.yaml#1"]').click();
  await expect(page.getByRole('heading', { level: 1, name: /^ChatConnection github/ })).toBeVisible();
  await note('a connection open');
  await objectView(page, 'ChatConnection', 'YAML');
  const yaml = yamlOf(page, 'chatconnection.yaml');
  await yaml.fill((await yaml.inputValue()) + 'spec: [\n');
  await expect(headState(page, 'No result: 1 problem stops the files loading')).toBeVisible();
  await expect(routeOf(page)).toHaveCount(0);
  const blocked = await discsAndBand(page, widths);
  widths.forEach((width, i) => {
    const all = seen.map(([state, m]) => `${state}: discs ${m[i].discs}, band ${m[i].band}`).join('; ');
    expect(new Set(seen.map(([, m]) => m[i].discs)).size, `the discs at ${width}px, by state: ${all}`).toBe(1);
    expect(new Set(seen.map(([, m]) => m[i].band)).size, `the band at ${width}px, by state: ${all}`).toBe(1);
    expect(blocked[i].band, `the band at ${width}px with no route, against ${all}`).toBe(seen[0][1][i].band);
  });
});

for (const width of [1060, 900]) {
  test(`at ${width}px a recipe opens with the page at its top`, async ({ page }) => {
    await page.setViewportSize({ width, height: 900 });
    await openRecipe(page, 'webhook-github');
    await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
    await expect(routeOf(page)).toHaveAccessibleName('The way of github/pull_request.opened');
    expect(await page.evaluate(() => window.scrollY)).toBe(0);
  });
}

test('a long list of events keeps its scroll, and the page its place, when one is chosen', async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 900 });
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  // The last of the other examples, in their box scrolled to its end.
  await page.locator('[data-key="toggle-others"]').click();
  const others = page.locator('#other-events');
  const last = others.locator('[data-key^="event:"]').last();
  await last.scrollIntoViewIfNeeded();
  const name = (await last.getAttribute('data-key'))!.replace(/^event:/, '');
  // Read in one go from the page as it is: each draw replaces the list, and a node held from an earlier one reads as unscrolled.
  const where = () => page.evaluate(() => ({ list: document.getElementById('other-events')!.scrollTop, page: window.scrollY }));
  const before = await where();
  expect(before.list, 'the box scrolled').toBeGreaterThan(0);
  await last.click();
  await ranAndDrawn(page, name);
  expect(await where(), 'the box and the page, the event chosen').toEqual(before);
  // The events of a connection none of whose Bindings a sample names, and that reads no header a sample marks read, are one list,
  // which scrolls when it is long, so that the report of the fourth is in the window.
  await goHome(page);
  await openRecipe(page, 'webhook-jira');
  await expect(page.getByRole('heading', { level: 1, name: 'Binding jira-plans' })).toBeVisible();
  await bindingView(page, 'YAML');
  const yaml = yamlOf(page, 'binding.yaml');
  await yaml.fill((await yaml.inputValue()).replace('name: jira-plans,', 'name: plans,'));
  await expect(page.getByRole('heading', { level: 1, name: /^Binding plans/ })).toBeVisible();
  await routeOf(page).locator('[data-key="object:chatconnection.yaml#1"]').click();
  await expect(page.getByRole('heading', { level: 1, name: /^ChatConnection jira/ })).toBeVisible();
  const list = page.locator('.event-list[data-key="events"]');
  await expect(list.locator('[data-key^="event:"]').first()).toBeVisible();
  expect(await list.locator('[data-key^="event:"]').count(), 'the events of the connection').toBeGreaterThan(6);
  expect(await page.evaluate(() => {
    const n = document.querySelector('.event-list[data-key="events"]')!;
    return n.scrollHeight > n.clientHeight;
  }), 'the list scrolls').toBe(true);
  const fourth = list.locator('[data-key^="event:"]').nth(3);
  const fourthName = (await fourth.getAttribute('data-key'))!.replace(/^event:/, '');
  await fourth.click();
  await ranAndDrawn(page, fourthName);
  await expect(page.getByRole('heading', { name: 'Report of ' + fourthName })).toBeInViewport();
});

// ranAndDrawn waits until the report of the event called name shows its result: the page draws it "Running it…" first, then again
// when the check of it comes in, which replaces the pane's nodes.
async function ranAndDrawn(page: Page, name: string): Promise<void> {
  const report = page.getByRole('region', { name: 'Report of ' + name });
  await expect(report).toHaveCount(1);
  await expect(report.getByText('Running it…', { exact: true })).toHaveCount(0);
  await expect(report.getByText('Not run in this check.', { exact: true })).toHaveCount(0);
}

// twelveObjects fills binding.yaml with webhook-github's three objects and three more sets of them, each in a namespace of its own.
async function twelveObjects(page: Page): Promise<void> {
  const recipe = path.resolve(__dirname, '..', '..', 'examples', 'recipes', 'webhook-github', 'kourier');
  const all = (await Promise.all(['chatconnection', 'agentbackend', 'binding'].map((f) => readFile(path.join(recipe, f + '.yaml'), 'utf8')))).join('\n---\n');
  await bindingView(page, 'YAML');
  const yaml = yamlOf(page, 'binding.yaml');
  const more = ['acme-a', 'acme-b', 'acme-c'].map((ns) => all.replace(/namespace: acme-webhooks/g, 'namespace: ' + ns));
  await yaml.fill((await yaml.inputValue()) + '\n---\n' + more.join('\n---\n'));
  await expect(page.getByRole('navigation', { name: 'Objects' }).locator('[data-key^="object:"]')).toHaveCount(12);
  await expect(page.getByRole('banner').getByText(/^(?:\d+ warnings?, no|No) problem/)).toBeVisible();
  await bindingView(page, 'Form');
}

test('at 1440x900 the header, the route and the objects not on it take at most 200px for a set of twelve objects', async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 900 });
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  await twelveObjects(page);
  await expect(routeOf(page)).toHaveAccessibleName('The way of github/pull_request.opened');
  const bottom = await page.locator('.objects-wrap').evaluate((node) => node.getBoundingClientRect().bottom);
  expect(bottom, 'the bottom of the objects, under the header').toBeLessThanOrEqual(200);
  expect(await page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth), 'sideways overflow').toBe(0);
});

test("on a phone the header and the route take at most 400px before the editor's title, and the header's height holds over a check", async ({ page }) => {
  await page.setViewportSize({ width: 420, height: 900 });
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  // In the page's coordinates: the window scrolls to the rule edited.
  const measure = () => page.evaluate(() => ({
    header: document.querySelector('header.top')!.getBoundingClientRect().height,
    route: document.querySelector('.objects-wrap')!.getBoundingClientRect().bottom + window.scrollY,
    title: document.querySelector('.editor h1')!.getBoundingClientRect().top + window.scrollY,
    overflow: document.documentElement.scrollWidth - window.innerWidth,
  }));
  const expected = await measure();
  expect(expected.route, 'the bottom of the route').toBeLessThanOrEqual(400);
  expect(expected.title, "the editor's title").toBeGreaterThanOrEqual(expected.route);
  expect(expected.overflow, 'sideways overflow').toBe(0);
  await actionOf(page).fill('^closed$');
  await expect(headState(page, '2 of 3 example events not as expected')).toBeVisible();
  const missed = await measure();
  expect(missed, 'as expected, then missed').toEqual(expected);
  // The mark of a save, and the longest verdict, hold the header's height too.
  await actionOf(page).fill('^(opened|reopened|synchronize|ready_for_review)$');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  await page.locator('[data-key="save-open"]').click();
  await expect(page.locator('[data-key="save-confirm"]')).toHaveText('Save 7 files');
  await page.locator('[data-key="save-confirm"]').click();
  await expect(headState(page, 'Saved 7 files')).toBeVisible();
  expect((await measure()).header, "the header's height with the mark of a save").toBe(expected.header);
  await actionOf(page).fill('^closed$');
  await expect(headState(page, '2 of 3 example events not as expected')).toBeVisible();
  await bindingView(page, 'YAML');
  const yaml = yamlOf(page, 'binding.yaml');
  await yaml.fill((await yaml.inputValue()) + unservedBinding);
  await expect(headState(page, '1 problem, 2 of 3 example events not as expected')).toBeVisible();
  expect((await measure()).header, "the header's height under the longest verdict").toBe(expected.header);
});

test('the keyboard goes from the event shown to its report, by a control seen only when it has the focus', async ({ page }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  const toReport = page.locator('[data-key="to-report"]');
  await expect(toReport).toHaveCount(1);
  expect(await toReport.evaluate((node) => node.getBoundingClientRect().width), 'its width, without the focus').toBeLessThanOrEqual(1);
  // Choose the second event by the keyboard: the list stays as it is, and its control comes after it.
  const draft = page.locator('[data-key="event:github/pull_request.draft"]');
  await draft.focus();
  await page.keyboard.press('Enter');
  const title = page.getByRole('heading', { name: 'Report of github/pull_request.draft' });
  await expect(title).toBeVisible();
  await expect(draft).toBeFocused();
  await page.keyboard.press('Tab');
  await expect(toReport).toBeFocused();
  await expect(toReport).toHaveText('Go to its report');
  await expect(toReport).toBeInViewport({ ratio: 1 });
  await page.keyboard.press('Enter');
  await expect(title).toBeFocused();
  await expect(page.locator('[data-key^="event:"]').nth(1)).toHaveAttribute('data-key', 'event:github/pull_request.draft');
});

// motionLog makes the page note the id of each motion it starts, and returns what it noted since the last call.
async function motionLog(page: Page): Promise<() => Promise<string[]>> {
  await page.evaluate(() => {
    const w = window as unknown as { motions: string[] };
    w.motions = [];
    const animate = Element.prototype.animate;
    Element.prototype.animate = function (this: Element, frames: Keyframe[] | PropertyIndexedKeyframes | null, options?: number | KeyframeAnimationOptions) {
      w.motions.push(typeof options === 'object' && options.id !== undefined ? options.id : '(no id)');
      return animate.call(this, frames, options);
    };
  });
  return () => page.evaluate(() => (window as unknown as { motions: string[] }).motions.splice(0));
}

for (const reduce of [false, true]) {
  test(`the page moves what a check changed, and nothing else${reduce ? ', and nothing at all with reduced motion' : ''}`, async ({ page }) => {
    if (reduce) {
      await page.emulateMedia({ reducedMotion: 'reduce' });
    }
    const motions = await motionLog(page);
    await openRecipe(page, 'webhook-github');
    await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
    // Opening the set draws its route for the first time, which does not move: only the header's verdict comes in, once the first
    // check has it.
    const opened = await motions();
    expect(reduce ? opened : opened.filter((m) => m !== 'arrive'), 'opening the set').toEqual([]);
    await actionOf(page).fill('^closed$');
    await expect(headState(page, '2 of 3 example events not as expected')).toBeVisible();
    const missed = await motions();
    if (reduce) {
      expect(missed, 'a miss').toEqual([]);
    } else {
      // Two legs to the Binding, then its words; the header's state, the two events' states and the trigger's pill come in.
      expect(missed.filter((m) => m === 'leg'), 'the legs drawn').toHaveLength(2);
      expect(missed, 'a miss').toEqual(expect.arrayContaining(['leg', 'words', 'arrive']));
      expect(missed.filter((m) => !['leg', 'words', 'arrive'].includes(m)), 'other motions').toEqual([]);
    }
    // A check that changes nothing the page shows moves nothing, once the miss's motion is over.
    await page.waitForFunction(() => document.getAnimations().length === 0);
    await motions();
    const draft = page.locator('[data-key="form:binding.yaml#1|exclude|spec.chat.triggers[0].exclude.draft"]');
    const checked = page.waitForResponse((r) => new URL(r.url()).pathname === '/api/change');
    await draft.fill('^(true)$');
    await checked;
    await page.evaluate(() => new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(done))));
    expect(await motions(), 'a check that changes nothing').toEqual([]);
    // A fold the person opens unfolds.
    await page.getByRole('button', { name: /^What the connection read \(\d+ fields\)$/ }).click();
    expect(await motions(), 'a fold opened').toEqual(reduce ? [] : ['unfold', 'turn']);
    // Going to the connection and back to the Binding, with nothing changed, draws no way again: the Binding's way is as it was.
    await page.waitForFunction(() => document.getAnimations().length === 0);
    await motions();
    await routeOf(page).locator('[data-key="object:chatconnection.yaml#1"]').click();
    await expect(page.getByRole('heading', { level: 1, name: /^ChatConnection github/ })).toBeVisible();
    await routeOf(page).locator('[data-key="object:binding.yaml#1"]').click();
    await expect(routeOf(page)).toHaveAccessibleName('The way of github/pull_request.opened');
    expect((await motions()).filter((m) => m === 'leg' || m === 'words'), 'the way of the Binding opened again').toEqual([]);
  });
}

// The start screen over a set: the header's title shows it, Back to your files and the history's Back and Forward go between
// it and the set, and a recipe or an empty start takes the set's place while no directory holds it.

// recipeText is the text of file in the recipe called name, as the repository holds it and the binary carries it.
async function recipeText(name: string, file: string): Promise<string> {
  return readFile(path.resolve(__dirname, '..', '..', 'examples', 'recipes', name, 'kourier', file), 'utf8');
}

// brand is the header's title while it is the control that shows the start screen.
function brand(page: Page) {
  return page.getByRole('banner').getByRole('button', { name: 'Agent Kourier ui: show the start screen' });
}

// backToFiles is the start screen's way back to the set it is shown over.
function backToFiles(page: Page) {
  return page.getByRole('button', { name: 'Back to your files' });
}

// question is the question asked before the set's files are replaced.
function question(page: Page) {
  return page.getByRole('dialog', { name: /^Replace your / });
}

// goHome shows the start screen from a set, through the header's title, and waits for it.
async function goHome(page: Page): Promise<void> {
  await brand(page).click();
  await expect(backToFiles(page)).toBeFocused();
}

test('the title shows the start screen over a set, and Back to your files returns to the text typed, with the focus in it', async ({ page }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  // The title alone is the way back: the mark, the name and "ui", with a tooltip, and the name underlined while it is hovered or
  // has the keyboard's focus.
  await expect(brand(page)).toHaveAttribute('title', 'Back to the start screen');
  await expect(brand(page)).toHaveText('Agent Kourier ui');
  await expect(brand(page).locator('svg')).toHaveCount(0);
  const name = brand(page).locator('.brand-name');
  await expect(name).toHaveCSS('text-decoration-line', 'none');
  await brand(page).hover();
  await expect(name).toHaveCSS('text-decoration-line', 'underline');
  await page.mouse.move(0, 800);
  await expect(name).toHaveCSS('text-decoration-line', 'none');
  await page.locator('.skip').focus();
  await page.keyboard.press('Tab');
  await expect(brand(page)).toBeFocused();
  await expect(name).toHaveCSS('text-decoration-line', 'underline');
  await bindingView(page, 'YAML');
  const yaml = yamlOf(page, 'binding.yaml');
  const text = (await yaml.inputValue()) + '# typed before the start screen\n';
  await yaml.fill(text);
  await brand(page).click(); // within the pause: the text is not sent yet, and goes as it would
  await expect(backToFiles(page)).toBeFocused();
  await expect(page.getByText('3 files, not saved yet', { exact: true })).toBeVisible();
  await expect(page.getByRole('heading', { level: 1, name: 'Start a set of files' })).toBeVisible();
  // On the start screen the title is no control; the header still speaks of the set.
  await expect(brand(page)).toHaveCount(0);
  await expect(headState(page, 'Not saved yet')).toBeVisible();
  await expect(page.locator('[data-key="save-open"]')).toBeVisible();
  await backToFiles(page).click();
  await expect(page.getByRole('heading', { level: 1, name: 'Binding github-reviews' })).toBeVisible();
  await expect(yaml).toBeFocused();
  await expect(yaml).toHaveValue(text);
  // The text reached the server: the start screen, drawn from its State, and the view again have it.
  await page.locator('[data-key="object:chatconnection.yaml#1"]').click();
  await page.locator('[data-key="object:binding.yaml#1"]').click();
  await expect(yaml).toHaveValue(text);
});

test('a recipe nobody edited gives its place to another with no question', async ({ page }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  await goHome(page);
  await openRecipe(page, 'webhook-jira');
  await expect(page.getByRole('heading', { level: 1, name: 'Binding jira-plans' })).toBeVisible();
  await expect(page.getByRole('heading', { level: 1, name: 'Binding jira-plans' })).toBeFocused();
  await expect(question(page)).toHaveCount(0);
  await expect(page.getByRole('navigation', { name: 'Objects' }).locator('[data-key^="object:"]')).toHaveCount(3);
});

test('an edited set is replaced only once the person says so: Escape and Keep my files keep it', async ({ page }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  await actionOf(page).fill('^closed$');
  await expect(headState(page, '2 of 3 example events not as expected')).toBeVisible();
  await goHome(page);
  await openRecipe(page, 'webhook-jira');
  const q = question(page);
  await expect(q).toBeVisible();
  await expect(q).toContainText('The recipe webhook-jira takes the place of your 3 files. They are not saved, and the page cannot bring them back.');
  await expect(q.getByRole('button', { name: 'Keep my files' })).toBeFocused();
  await expect(q.getByRole('button', { name: 'Replace with webhook-jira' })).toBeVisible();
  await page.keyboard.press('Escape');
  await expect(q).toHaveCount(0);
  await expect(page.locator('[data-key="recipe:webhook-jira"]')).toBeFocused();
  await openRecipe(page, 'webhook-jira');
  await q.getByRole('button', { name: 'Keep my files' }).click();
  await expect(q).toHaveCount(0);
  await backToFiles(page).click();
  await expect(page.getByRole('heading', { level: 1, name: 'Binding github-reviews' })).toBeVisible();
  await expect(actionOf(page)).toHaveValue('^closed$');
  await goHome(page);
  await openRecipe(page, 'webhook-jira');
  await q.getByRole('button', { name: 'Replace with webhook-jira' }).click();
  await expect(page.getByRole('heading', { level: 1, name: 'Binding jira-plans' })).toBeVisible();
  await bindingView(page, 'YAML');
  await expect(yamlOf(page, 'binding.yaml')).toHaveValue(await recipeText('webhook-jira', 'binding.yaml'));
});

test('Start empty from an edited set asks, then empties it, with the add form open', async ({ page }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  await bindingForm(page, 'github-reviews').getByRole('textbox', { name: 'Channel', exact: true }).fill('acme/gadgets');
  await goHome(page);
  await page.locator('[data-key="start-empty"]').click();
  const q = question(page);
  await expect(q).toContainText('Starting empty removes your 3 files. They are not saved, and the page cannot bring them back.');
  await q.getByRole('button', { name: 'Replace with an empty set' }).click();
  await expect(page.getByRole('heading', { level: 1, name: 'No file yet' })).toBeVisible();
  await expect(page.locator('[data-key="add-offer"]')).toBeFocused();
  await expect(page.locator('[data-key="save-open"]')).toBeHidden();
  await expect(page.getByRole('banner').locator('.head-state')).toBeEmpty();
});

test('once a save has put the set in the directory, the start screen offers no recipe and says how to start another', async ({ page }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  await page.locator('[data-key="save-open"]').click();
  await expect(page.locator('[data-key="save-confirm"]')).toHaveText('Save 7 files');
  await page.locator('[data-key="save-confirm"]').click();
  await expect(headState(page, 'Saved 7 files')).toBeVisible();
  await goHome(page);
  await expect(page.getByText('3 files, saved', { exact: true })).toBeVisible();
  await expect(page.getByRole('heading', { level: 1, name: 'Your set of files' })).toBeVisible();
  await expect(page.getByRole('heading', { name: 'Another set' })).toBeVisible();
  await expect(page.getByRole('heading', { name: 'Files you already have' })).toHaveCount(0);
  await expect(page.getByText('agent-kourier ui --config <another directory>', { exact: true })).toBeVisible();
  await expect(page.locator('[data-key^="recipe:"]')).toHaveCount(0);
  await expect(page.locator('[data-key="start-empty"]')).toHaveCount(0);
  await backToFiles(page).click();
  await expect(page.getByRole('heading', { level: 1, name: 'Binding github-reviews' })).toBeVisible();
});

test("the history's Back shows the start screen and Forward the set, with no question, and a reload keeps where it is", async ({ page }) => {
  const dialogs: string[] = [];
  page.on('dialog', (d) => {
    dialogs.push(d.type());
    void d.accept();
  });
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'Not saved yet')).toBeVisible();
  const before = await page.evaluate(() => history.length);
  await page.goBack();
  await expect(backToFiles(page)).toBeFocused();
  await page.goForward();
  await expect(page.getByRole('heading', { level: 1, name: 'Binding github-reviews' })).toBeVisible();
  await goHome(page); // the title goes back in the history too: Forward returns
  await page.goForward();
  await expect(page.getByRole('heading', { level: 1, name: 'Binding github-reviews' })).toBeVisible();
  await page.goBack();
  await expect(backToFiles(page)).toBeVisible();
  await backToFiles(page).click(); // the set's entry again, in place of the one Forward had
  await expect(page.getByRole('heading', { level: 1, name: 'Binding github-reviews' })).toBeVisible();
  expect(await page.evaluate(() => history.length), 'the entries of the history').toBe(before);
  expect(page.url().includes('#'), 'the address has a fragment').toBe(false);
  expect(dialogs, 'the questions the browser asked').toEqual([]);
  // A reload keeps the entry, and shows what it is of: the set, and after Back the start screen over it.
  await page.reload();
  await expect(page.getByRole('heading', { level: 1, name: 'Binding github-reviews' })).toBeVisible();
  await page.goBack();
  await expect(backToFiles(page)).toBeFocused();
  await page.reload();
  await expect(backToFiles(page)).toBeVisible();
  expect(dialogs.filter((t) => t !== 'beforeunload'), 'the questions the browser asked, but before a reload').toEqual([]);
});

test('a replacement drops what the page kept of the set by name: text held, a draft rule, the add form and the undo of the view', async ({ page, ui }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  const draft = page.locator('[data-key="form:binding.yaml#1|match-add|spec.chat.triggers[0]:pattern"]');
  await draft.fill('typed in the old set');
  await page.locator('[data-key="add-toggle"]').click();
  await page.getByRole('form', { name: 'Add an object' }).locator('[data-key="add-input:name"]').fill('old-name');
  await bindingView(page, 'YAML');
  // The text typed in binding.yaml is held on its way, and answered 422 only once the replacement waits behind it: the page then
  // holds that text, as it holds any the server did not take, and must drop it with the old set.
  let release = () => {};
  const held = new Promise<void>((resolve) => (release = resolve));
  await page.route('**/api/change', async (route) => {
    if ((route.request().postData() ?? '').includes('"replaceFile"')) {
      await held;
      await route.fulfill({ status: 422, contentType: 'application/json', body: '{"error":"apply a change: refused: held by the test"}' });
      return;
    }
    await route.continue();
  });
  const yaml = yamlOf(page, 'binding.yaml');
  const sent = page.waitForRequest((r) => r.url().endsWith('/api/change') && (r.postData() ?? '').includes('"replaceFile"'));
  await yaml.fill((await yaml.inputValue()) + '# the old set\n');
  await sent;
  await goHome(page);
  await openRecipe(page, 'webhook-jira');
  await question(page).getByRole('button', { name: 'Replace with webhook-jira' }).click();
  release();
  await expect(page.getByRole('heading', { level: 1, name: 'Binding jira-plans' })).toBeVisible();
  await page.unroute('**/api/change');
  await allowRefusal(ui.problems, 422, '/api/change');
  await expect(page.getByRole('alert')).toBeHidden();
  await expect(yaml).toHaveValue(await recipeText('webhook-jira', 'binding.yaml'));
  await yaml.focus();
  await page.keyboard.press('ControlOrMeta+z');
  await expect(yaml).toHaveValue(await recipeText('webhook-jira', 'binding.yaml'));
  await expect(page.getByRole('form', { name: 'Add an object' })).toBeHidden();
  await page.locator('[data-key="add-toggle"]').click();
  await expect(page.getByRole('form', { name: 'Add an object' }).locator('[data-key="add-input:name"]')).not.toHaveValue('old-name');
  await bindingView(page, 'Form');
  await expect(draft).toHaveValue('');
  // Nothing of the old set reached the new one: saved, the directory holds the recipe's files as they are.
  await page.locator('[data-key="save-open"]').click();
  await expect(page.locator('[data-key="save-confirm"]')).toHaveText('Save 7 files');
  await page.locator('[data-key="save-confirm"]').click();
  await expect(headState(page, 'Saved 7 files')).toBeVisible();
  for (const file of ['agentbackend.yaml', 'binding.yaml', 'chatconnection.yaml']) {
    expect(await readFile(path.join(ui.dir, file), 'utf8'), file).toBe(await recipeText('webhook-jira', file));
  }
});

test("a tab whose set another tab replaced drops its own text with the old set, and its change's 409 writes none of it", async ({ page }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  await bindingView(page, 'YAML');
  // The second tab is opened from the first, whose session storage, the token in it, it takes.
  const [other] = await Promise.all([page.context().waitForEvent('page'), page.evaluate(() => void window.open(window.location.href))]);
  await expect(other.getByRole('heading', { level: 1, name: 'Binding github-reviews' })).toBeVisible();
  await expect(other.getByRole('banner').getByText('No problem, 3 example events as expected', { exact: true })).toBeVisible();
  await bindingView(other, 'YAML');
  await goHome(page);
  await openRecipe(page, 'webhook-jira'); // a recipe nobody edited: no question
  await expect(page.getByRole('heading', { level: 1, name: 'Binding jira-plans' })).toBeVisible();
  // The other tab still shows the old set, and types in its binding.yaml: the change is of an old revision.
  const yaml = yamlOf(other, 'binding.yaml');
  await yaml.fill((await yaml.inputValue()) + '# typed in the other tab\n');
  await expect(other.getByRole('alert')).toContainText('The set was replaced in another tab');
  await expect(other.getByRole('heading', { level: 1, name: 'Binding jira-plans' })).toBeVisible();
  await expect(yaml).toHaveValue(await recipeText('webhook-jira', 'binding.yaml'));
  await other.close();
  // The server's set is the recipe's: the first tab, asked again, shows it.
  await page.locator('[data-key="object:chatconnection.yaml#1"]').click();
  await page.locator('[data-key="object:binding.yaml#1"]').click();
  await expect(yamlOf(page, 'binding.yaml')).toHaveValue(await recipeText('webhook-jira', 'binding.yaml'));
});

test('a rule typed in an add row and not added, or a value typed in the add form, is asked about before a replacement', async ({ page }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  const draft = page.locator('[data-key="form:binding.yaml#1|match-add|spec.chat.triggers[0]:pattern"]');
  await draft.fill('^typed$');
  await goHome(page);
  await openRecipe(page, 'webhook-jira');
  await expect(question(page)).toBeVisible();
  await page.keyboard.press('Escape');
  await backToFiles(page).click();
  await draft.fill('');
  await page.locator('[data-key="add-toggle"]').click();
  await page.getByRole('form', { name: 'Add an object' }).locator('[data-key="add-input:name"]').fill('typed-name');
  await goHome(page);
  await openRecipe(page, 'webhook-jira');
  await expect(question(page)).toBeVisible();
  await page.keyboard.press('Escape');
  await expect(question(page)).toHaveCount(0);
});

// The header with the longest verdict the page gives, at the widths where its layout changes: the title, which is the way back, is in
// view and at least 24px, nothing goes past the header's right padding, and the header is as tall as when the title was not a control
// (measured on the build before it was one, with the same verdict).
test('the title, the way back to the start screen, is in view at every width, under the longest verdict, and the header keeps its height', async ({ page }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  const heights: Record<number, number> = { 1440: 60, 1280: 60, 1200: 60, 1100: 81, 1024: 81, 900: 81, 760: 121, 420: 156, 360: 174 };
  for (const [width, height] of Object.entries(heights).map(([w, h]) => [Number(w), h]).sort((a, b) => b[0] - a[0])) {
    await page.setViewportSize({ width, height: 900 });
    // One synchronous step: the verdict's text is set, the header measured and the text put back, so no draw comes between.
    const m = await page.evaluate((long) => {
      const pill = document.querySelector('.head-state .pill')!;
      const text = [...pill.querySelectorAll('*'), pill].flatMap((e) => [...e.childNodes]).find((c) => c.nodeType === 3 && c.textContent!.trim() !== '')!;
      const was = text.textContent;
      text.textContent = long;
      const top = document.querySelector('header.top') as HTMLElement;
      const edge = document.documentElement.clientWidth - parseFloat(getComputedStyle(top).paddingRight);
      const shown = [...top.querySelectorAll('*')].filter((n) => n.getClientRects().length > 0);
      const right = Math.max(...shown.map((n) => n.getBoundingClientRect().right));
      const box = document.querySelector('[data-key="brand"]')!.getBoundingClientRect();
      const out = {
        height: Math.round(top.getBoundingClientRect().height), past: right - edge, scroll: document.documentElement.scrollWidth - document.documentElement.clientWidth,
        box: { width: box.width, height: box.height, left: box.left, right: box.right, top: box.top, bottom: box.bottom },
      };
      text.textContent = was;
      return out;
    }, '12 problems, 12 of 13 example events not as expected');
    expect(m.height, `the header's height at ${width}px`).toBe(height);
    expect(m.past, `how far the header's content goes past its right padding at ${width}px`).toBeLessThanOrEqual(0.5);
    expect(m.scroll, `the page's overflow at ${width}px`).toBe(0);
    expect(m.box.height, `the way back's height at ${width}px`).toBeGreaterThanOrEqual(24);
    expect(m.box.width, `the way back's width at ${width}px`).toBeGreaterThanOrEqual(24);
    expect(m.box.left >= 0 && m.box.top >= 0 && m.box.right <= width && m.box.bottom <= 900, `the way back in the window at ${width}px`).toBe(true);
    await expect(brand(page)).toBeVisible();
  }
});

// otherTab opens a second tab of the page from page, whose session storage, the token in it, it takes, and waits for its set's
// Binding called binding.
async function otherTab(page: Page, binding: string): Promise<Page> {
  const [other] = await Promise.all([page.context().waitForEvent('page'), page.evaluate(() => void window.open(window.location.href))]);
  await expect(other.getByRole('heading', { level: 1, name: 'Binding ' + binding })).toBeVisible();
  return other;
}

// Held is how the server's answer to a held change reaches the page: as it is; 204, as for a change applied whose check a newer one
// replaced; or, for a change of an old revision whose check a newer one replaced, 409 with where the set is in place of the State.
// Which of the three the server gives is a race between two checks, which the tests settle this way.
type Held = 'as is' | 204 | 'stale 409';

// holdTyped holds page's next change of typed text on its way to the server, until the release it returns is called: the change then
// reaches the server as it is, and its answer is the server's, or as answer says.
async function holdTyped(page: Page, answer: Held = 'as is'): Promise<() => Promise<void>> {
  let release = () => {};
  const held = new Promise<void>((resolve) => (release = resolve));
  let gone = () => {};
  const passed = new Promise<void>((resolve) => (gone = resolve));
  let failure: unknown = null;
  await page.route('**/api/change', async (route) => {
    if ((route.request().postData() ?? '').includes('"replaceFile"')) {
      await held;
      try {
        if (answer === 204) {
          await route.fetch(); // applied on the server, and answered as a change whose check a newer one replaced
          await route.fulfill({ status: 204, body: '' });
        } else if (answer === 'stale 409') {
          const real = await route.fetch(); // refused on the server as of an old revision, with the State of the set as it is
          if (real.status() !== 409) {
            throw new Error(`the held change was answered ${real.status()}, not 409`);
          }
          const st = await real.json();
          await route.fulfill({
            status: 409, contentType: 'application/json; charset=utf-8',
            body: JSON.stringify({ revision: st.revision, start: st.start, superseded: true }) + '\n',
          });
        } else {
          await route.continue();
        }
      } catch (e) {
        failure = e;
      } finally {
        gone();
      }
      return;
    }
    await route.continue();
  });
  return async () => {
    release();
    await passed; // the route is removed once the change it held has gone on
    await page.unroute('**/api/change');
    if (failure !== null) {
      throw new Error(`the held change did not go on: ${String(failure)}`);
    }
  };
}

// typeHeldThenReplace types in page's binding.yaml, holds the change on its way, and answers the question for webhook-jira with
// Replace: the replacement waits behind the text.
async function typeHeldThenReplace(page: Page, answer: Held = 'as is'): Promise<() => Promise<void>> {
  await bindingView(page, 'YAML');
  const release = await holdTyped(page, answer);
  const yaml = yamlOf(page, 'binding.yaml');
  const sent = page.waitForRequest((r) => r.url().endsWith('/api/change') && (r.postData() ?? '').includes('"replaceFile"'));
  await yaml.fill((await yaml.inputValue()) + '# typed in the first tab\n');
  await sent;
  await goHome(page);
  await openRecipe(page, 'webhook-jira');
  await question(page).getByRole('button', { name: 'Replace with webhook-jira' }).click();
  return release;
}

// serverSet is the set the server holds, as its API gives it to page: the first Binding's heading, and the channel in binding.yaml.
// It asks the API itself rather than open another tab, whose checks would cancel this tab's (204). A 204 here is asked again.
async function serverSet(page: Page): Promise<{ heading: string; channel: string }> {
  return page.evaluate(async () => {
    const token = window.sessionStorage.getItem('agent-kourier-ui-token') ?? '';
    for (let i = 0; i < 50; i++) {
      const r = await fetch('/api/state', { headers: { 'X-Kourier-Token': token }, cache: 'no-store', credentials: 'omit' });
      if (r.status === 204) {
        continue;
      }
      const st = await r.json();
      const binding = st.objects.find((o: { kind: string }) => o.kind === 'Binding');
      const text = st.files.find((f: { name: string }) => f.name === 'binding.yaml')?.text ?? '';
      return { heading: 'Binding ' + (binding?.name ?? ''), channel: (/^\s*channel: *(\S+)/m.exec(text) ?? ['', ''])[1] };
    }
    throw new Error('the server answered 204 fifty times in a row');
  });
}

const notReplaced = 'The set was not replaced: it changed since you were asked.';

test("a replacement answered while another tab edits the set is dropped, by the 409 of the text before it, and says so", async ({ page, ui }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  const other = await otherTab(page, 'github-reviews');
  const release = await typeHeldThenReplace(page);
  const edited = other.waitForResponse((r) => r.url().endsWith('/api/change') && r.status() === 200);
  await bindingForm(other, 'github-reviews').getByRole('textbox', { name: 'Channel', exact: true }).fill('acme/edited-in-b');
  await edited;
  const refused = page.waitForResponse((r) => r.url().endsWith('/api/change') && r.status() === 409);
  await release();
  await refused;
  await expect(page.getByRole('alert')).toContainText(notReplaced);
  expect(await serverSet(page), 'the set the server holds').toEqual({ heading: 'Binding github-reviews', channel: 'acme/edited-in-b' });
  // The alert stays over the checks the page asks for itself: going back to the files, and opening another object.
  await backToFiles(page).click();
  await page.locator('[data-key="object:chatconnection.yaml#1"]').click();
  await expect(page.getByRole('heading', { level: 1, name: /^ChatConnection / })).toBeVisible();
  await expect(page.getByRole('alert')).toContainText(notReplaced);
  await allowRefusal(ui.problems, 409, '/api/change');
});

test('a replacement answered while another tab replaces the set is dropped, and the page shows the other tab\'s set', async ({ page, ui }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  const other = await otherTab(page, 'github-reviews');
  const release = await typeHeldThenReplace(page);
  await goHome(other);
  await openRecipe(other, 'webhook-linear'); // the other tab edited nothing: no question
  await expect(other.getByRole('heading', { level: 1, name: 'Binding linear-plans' })).toBeVisible();
  // The text is of the set before: 409, whether a check of the other tab's replaced the one that came with it or not.
  const answered = page.waitForResponse((r) => r.url().endsWith('/api/change') && (r.request().postData() ?? '').includes('"replaceFile"'));
  await release();
  expect((await answered).status(), 'the answer to the text of the set before').toBe(409);
  await expect(page.getByRole('alert')).toContainText(notReplaced);
  await expect(page.getByRole('alert')).toContainText('The set was replaced in another tab');
  expect((await serverSet(page)).heading, 'the Binding of the set the server holds').toBe('Binding linear-plans');
  await allowRefusal(ui.problems, 409, '/api/change');
});

// typeWhileTheFilesCome releases page's held text, holds the check the page asks for after its answer, and meanwhile types typed at
// the end of binding.yaml, over the text the page still shows, and opens the ChatConnection, which the page wants at once. It lets the
// check go on once both are done, answered as first says, and returns once two checks have been answered with the files, with the
// bodies of the changes page sent from the release on.
async function typeWhileTheFilesCome(page: Page, release: () => Promise<void>, typed: string, first: 'as is' | 204): Promise<string[]> {
  let go = () => {};
  const held = new Promise<void>((resolve) => (go = resolve));
  let asked = 0;
  await page.route('**/api/state?*', async (route) => {
    await held;
    if (asked++ === 0 && first === 204) {
      await route.fulfill({ status: 204, body: '' }); // as when another tab's check replaced it
      return;
    }
    await route.continue();
  });
  const changes: string[] = [];
  let checks = 0;
  page.on('request', (r) => {
    if (r.url().endsWith('/api/change')) {
      changes.push(r.postData() ?? '');
    }
  });
  page.on('response', (r) => {
    if (r.url().includes('/api/state?') && r.status() === 200) {
      checks++;
    }
  });
  const checking = page.waitForRequest((r) => r.url().includes('/api/state?'));
  await release();
  await checking;
  const yaml = yamlOf(page, 'binding.yaml');
  await yaml.fill((await yaml.inputValue()) + typed);
  await page.locator('[data-key="object:chatconnection.yaml#1"]').click();
  go();
  await expect.poll(() => checks, { message: 'the checks answered after the release' }).toBeGreaterThanOrEqual(2);
  await page.unroute('**/api/state?*');
  return changes;
}

// textsOf is the text of every YAML view of page.
function textsOf(page: Page): Promise<string[]> {
  return page.locator('textarea').evaluateAll((nodes) => nodes.map((n) => (n as HTMLTextAreaElement).value));
}

test("a replacement behind a text refused as of an old revision, whose check another tab's replaced, is dropped, and the text is said lost", async ({ page, ui }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  const other = await otherTab(page, 'github-reviews');
  const release = await typeHeldThenReplace(page, 'stale 409');
  const edited = other.waitForResponse((r) => r.url().endsWith('/api/change') && r.status() === 200);
  await bindingForm(other, 'github-reviews').getByRole('textbox', { name: 'Channel', exact: true }).fill('acme/edited-in-b');
  await edited;
  await release();
  await expect(page.getByRole('alert')).toContainText(notReplaced + ' Your change to binding.yaml was not applied');
  expect(await serverSet(page), 'the set the server holds').toEqual({ heading: 'Binding github-reviews', channel: 'acme/edited-in-b' });
  await backToFiles(page).click();
  await expect(yamlOf(page, 'binding.yaml')).toHaveValue(/acme\/edited-in-b/);
  expect((await textsOf(page)).join(''), 'the YAML views').not.toContain('# typed in the first tab');
  await allowRefusal(ui.problems, 409, '/api/change');
});

test("a text refused as of an old revision, whose check another tab's replaced, is said lost with what was typed before the files came, and neither is sent", async ({ page, ui }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  const other = await otherTab(page, 'github-reviews');
  await bindingView(page, 'YAML');
  const release = await holdTyped(page, 'stale 409');
  const yaml = yamlOf(page, 'binding.yaml');
  const sent = page.waitForRequest((r) => r.url().endsWith('/api/change') && (r.postData() ?? '').includes('"replaceFile"'));
  await yaml.fill((await yaml.inputValue()) + '# typed first\n');
  await sent;
  const edited = other.waitForResponse((r) => r.url().endsWith('/api/change') && r.status() === 200);
  await bindingForm(other, 'github-reviews').getByRole('textbox', { name: 'Channel', exact: true }).fill('acme/edited-in-b');
  await edited;
  const changes = await typeWhileTheFilesCome(page, release, '# typed meanwhile\n', 'as is');
  await expect(page.getByRole('heading', { level: 1, name: /^ChatConnection / })).toBeVisible();
  await expect(page.getByRole('alert')).toContainText('Your change to binding.yaml was not applied');
  expect(changes, 'the changes sent after the 409').toEqual([]);
  expect(await serverSet(page), 'the set the server holds').toEqual({ heading: 'Binding github-reviews', channel: 'acme/edited-in-b' });
  await page.locator('[data-key="object:binding.yaml#1"]').click();
  await expect(yamlOf(page, 'binding.yaml')).toHaveValue(/acme\/edited-in-b/);
  expect((await textsOf(page)).join(''), 'the YAML views').not.toMatch(/# typed (first|meanwhile)/);
  await allowRefusal(ui.problems, 409, '/api/change');
});

test("after another tab replaced the set, a text refused as of the old one, whose check was replaced, sends nothing of it, nor what was typed before the files came", async ({ page, ui }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  const other = await otherTab(page, 'github-reviews');
  await bindingView(page, 'YAML');
  const release = await holdTyped(page, 'stale 409');
  const yaml = yamlOf(page, 'binding.yaml');
  const sent = page.waitForRequest((r) => r.url().endsWith('/api/change') && (r.postData() ?? '').includes('"replaceFile"'));
  await yaml.fill((await yaml.inputValue()) + '# typed first\n');
  await sent;
  await goHome(other);
  await openRecipe(other, 'webhook-linear'); // the other tab edited nothing: no question
  await expect(other.getByRole('heading', { level: 1, name: 'Binding linear-plans' })).toBeVisible();
  // The check that brings the new set is itself replaced by another tab's first: the page asks again, and sends nothing meanwhile.
  const changes = await typeWhileTheFilesCome(page, release, '# typed meanwhile\n', 204);
  await expect(page.getByRole('heading', { level: 1, name: 'Binding linear-plans' })).toBeVisible();
  await expect(page.getByRole('alert')).toContainText('The set was replaced in another tab');
  expect(changes, 'the changes sent after the 409').toEqual([]);
  expect((await textsOf(page)).join(''), 'the YAML views').not.toMatch(/# typed (first|meanwhile)/);
  expect((await serverSet(page)).heading, 'the Binding of the set the server holds').toBe('Binding linear-plans');
  await allowRefusal(ui.problems, 409, '/api/change');
});

// A preview of an old revision is answered 409, with the State of the set as it is or, when another tab's check replaced the one that
// came with it, with where the set is (Held). Text typed in the YAML view before the page has the set as it is was typed over the old
// text: it is not sent, and the alert says so.
for (const answer of ['as is', 'stale 409'] as const) {
  test(`text typed while a preview of an old revision is answered ${answer === 'as is' ? 'with its State' : '409 with no State'} is said lost, and not sent`, async ({ page, ui }) => {
    await openRecipe(page, 'webhook-github');
    await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
    await bindingView(page, 'YAML');
    const other = await otherTab(page, 'github-reviews');
    const edited = other.waitForResponse((r) => r.url().endsWith('/api/change') && r.status() === 200);
    await bindingForm(other, 'github-reviews').getByRole('textbox', { name: 'Channel', exact: true }).fill('acme/edited-in-b');
    await edited;
    // What brings the set as it is waits until the text is typed: the 409 itself, or the check the page asks for after it.
    let go = () => {};
    const held = new Promise<void>((resolve) => (go = resolve));
    await page.route('**/api/save/preview', async (route) => {
      const real = await route.fetch();
      if (real.status() !== 409) {
        throw new Error(`the preview was answered ${real.status()}, not 409`);
      }
      if (answer === 'as is') {
        await held;
        await route.fulfill({ response: real });
        return;
      }
      const st = await real.json();
      await route.fulfill({
        status: 409, contentType: 'application/json; charset=utf-8',
        body: JSON.stringify({ revision: st.revision, start: st.start, superseded: true }) + '\n',
      });
    });
    await page.route('**/api/state?*', async (route) => {
      await held;
      await route.continue();
    });
    const changes: string[] = [];
    page.on('request', (r) => {
      if (r.url().endsWith('/api/change')) {
        changes.push(r.postData() ?? '');
      }
    });
    const waiting = answer === 'as is'
      ? page.waitForRequest((r) => r.url().endsWith('/api/save/preview'))
      : page.waitForRequest((r) => r.url().includes('/api/state?'));
    await page.locator('[data-key="save-open"]').click();
    await waiting;
    await page.keyboard.press('Escape'); // the panel closes, and the YAML view takes typing again
    const yaml = yamlOf(page, 'binding.yaml');
    await yaml.fill((await yaml.inputValue()) + '# typed meanwhile\n');
    go();
    await expect(page.getByRole('alert')).toContainText('Your change to binding.yaml was not applied');
    await expect(yaml).toHaveValue(/acme\/edited-in-b/);
    await page.unroute('**/api/state?*');
    // A check of another object, asked for now and answered, comes after anything the page would have sent of the text.
    const checked = page.waitForResponse((r) => r.url().includes('/api/state?') && r.url().includes('ChatConnection') && r.status() === 200);
    await page.locator('[data-key="object:chatconnection.yaml#1"]').click();
    await checked;
    await expect(page.getByRole('alert'), 'the alert, over the checks the page asked for').toContainText('Your change to binding.yaml was not applied');
    expect(changes, 'the changes sent from the preview on').toEqual([]);
    expect(await serverSet(page), 'the set the server holds').toEqual({ heading: 'Binding github-reviews', channel: 'acme/edited-in-b' });
    expect((await textsOf(page)).join(''), 'the YAML views').not.toContain('# typed meanwhile');
    await allowRefusal(ui.problems, 409, '/api/save/preview');
  });
}

// pausedChecks answers page's first answered checks 204, as a check that another tab's replaced, and the others as the server does,
// and returns the times at which each check was asked for.
async function pausedChecks(page: Page, answered: number): Promise<number[]> {
  const times: number[] = [];
  await page.route('**/api/state?*', async (route) => {
    times.push(Date.now());
    if (times.length <= answered) {
      await route.fulfill({ status: 204, body: '' });
      return;
    }
    await route.continue();
  });
  return times;
}

for (const replaced of [1, 2]) {
  test(`a tab whose first ${replaced === 1 ? 'check' : 'two checks'} another tab's replaced asks again after a pause, and draws the files with no reload`, async ({ page }) => {
    const times = await pausedChecks(page, replaced);
    await page.reload();
    await expect(page.getByRole('heading', { level: 1, name: 'Start a set of files' })).toBeVisible();
    expect(times.length, 'the checks asked for').toBe(replaced + 1);
    // The pause before a check, 300 ms, and twice the pause before after each 204 in a row.
    for (let i = 1; i < times.length; i++) {
      expect(times[i] - times[i - 1], `the pause before check ${i + 1}`).toBeGreaterThanOrEqual(300 * 2 ** (i - 1) - 20);
    }
  });
}

test('a check that another tab\'s replaced while this tab wants a newer one is not asked again', async ({ page }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  await page.clock.install(); // the page's timers run only when the test moves its clock
  let go = () => {};
  const held = new Promise<void>((resolve) => (go = resolve));
  const asked: string[] = [];
  await page.route('**/api/state?*', async (route) => {
    asked.push(new URL(route.request().url()).searchParams.get('open') ?? '');
    if (asked.length === 1) {
      await held;
      await route.fulfill({ status: 204, body: '' });
      return;
    }
    await route.continue();
  });
  const first = page.waitForRequest((r) => r.url().includes('/api/state?'));
  await page.locator('[data-key="object:chatconnection.yaml#1"]').click();
  await first;
  await page.locator('[data-key="object:agentbackend.yaml#1"]').click(); // wanted while the check in flight waits
  go();
  await expect(page.getByRole('heading', { level: 1, name: /^AgentBackend / })).toBeVisible();
  // The page's clock is moved past the longest pause before a check asked again after a 204, so that such a check, had a timer been
  // set, is asked for before the next check of this tab's, which marks the end of the list.
  await page.clock.runFor(5000);
  const binding = page.waitForResponse((r) => r.url().includes('/api/state?') && r.url().includes('Binding') && r.status() === 200);
  await page.locator('[data-key="object:binding.yaml#1"]').click();
  await binding;
  expect(asked.map((open) => open.split('/')[0]), 'the checks asked for').toEqual(['ChatConnection', 'AgentBackend', 'Binding']);
});

test('a replacement with no question is dropped when a check brings another tab\'s edit before it is sent', async ({ page }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  const other = await otherTab(page, 'github-reviews');
  // A check of this page's is held on its way, so that the replacement waits behind it and the other tab's edit is made meanwhile.
  let release = () => {};
  const held = new Promise<void>((resolve) => (release = resolve));
  let gone = () => {};
  const passed = new Promise<void>((resolve) => (gone = resolve));
  await page.route('**/api/state?*', async (route) => {
    await held;
    await route.continue();
    gone();
  });
  const asked = page.waitForRequest((r) => r.url().includes('/api/state?'));
  await page.locator('[data-key="object:chatconnection.yaml#1"]').click();
  await asked;
  await goHome(page);
  await openRecipe(page, 'webhook-jira'); // the set is the recipe as chosen, as this page knows it: no question
  await expect(question(page)).toHaveCount(0);
  const edited = other.waitForResponse((r) => r.url().endsWith('/api/change') && r.status() === 200);
  await bindingForm(other, 'github-reviews').getByRole('textbox', { name: 'Channel', exact: true }).fill('acme/edited-in-b');
  await edited;
  release();
  await passed;
  await page.unroute('**/api/state?*');
  await expect(page.getByRole('alert')).toContainText(notReplaced);
  expect(await serverSet(page), 'the set the server holds').toEqual({ heading: 'Binding github-reviews', channel: 'acme/edited-in-b' });
});

// The replacement goes through when only this tab's own change, sent before it, moved the set on: answered with its State, or with
// 204, whose check gives the revision.
for (const answer of ['as is', 204] as const) {
  test(`a replacement behind this tab's own text goes through when the text is answered ${answer === 204 ? '204' : 'with its State'}`, async ({ page }) => {
    await openRecipe(page, 'webhook-github');
    await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
    const release = await typeHeldThenReplace(page, answer);
    await release();
    await expect(page.getByRole('heading', { level: 1, name: 'Binding jira-plans' })).toBeVisible();
    await expect(page.getByRole('alert')).toBeHidden();
    expect((await serverSet(page)).heading, 'the Binding of the set the server holds').toBe('Binding jira-plans');
    await expect(page.getByRole('alert')).toBeHidden();
  });
}

// typeAnswered204 types in page's binding.yaml, whose change is applied and answered 204, and holds the check that follows until the
// release it returns is called: the page does not know the revision its text made while the check is held.
async function typeAnswered204(page: Page): Promise<() => Promise<void>> {
  await bindingView(page, 'YAML');
  let release = () => {};
  const held = new Promise<void>((resolve) => (release = resolve));
  let gone = () => {};
  const passed = new Promise<void>((resolve) => (gone = resolve));
  let checks = 0;
  await page.route('**/api/change', async (route) => {
    if ((route.request().postData() ?? '').includes('"replaceFile"')) {
      await route.fetch();
      await route.fulfill({ status: 204, body: '' });
      return;
    }
    await route.continue();
  });
  await page.route('**/api/state?*', async (route) => {
    if (checks++ === 0) {
      await held;
      await route.continue();
      gone();
      return;
    }
    await route.continue();
  });
  const checked = page.waitForRequest((r) => r.url().includes('/api/state?'));
  const yaml = yamlOf(page, 'binding.yaml');
  await yaml.fill((await yaml.inputValue()) + '# typed and answered 204\n');
  await checked;
  return async () => {
    release();
    await passed;
    await page.unroute('**/api/state?*');
    await page.unroute('**/api/change');
  };
}

test('a replacement chosen while the check after a 204 of this tab is to come starts from the revision that change made', async ({ page }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  const release = await typeAnswered204(page);
  await goHome(page);
  await openRecipe(page, 'webhook-jira');
  await question(page).getByRole('button', { name: 'Replace with webhook-jira' }).click();
  await release();
  await expect(page.getByRole('heading', { level: 1, name: 'Binding jira-plans' })).toBeVisible();
  await expect(page.getByRole('alert')).toBeHidden();
  expect((await serverSet(page)).heading, 'the Binding of the set the server holds').toBe('Binding jira-plans');
});

test("a replacement chosen while the check after a 204 of this tab is to come is dropped when another tab edits meanwhile", async ({ page }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  const other = await otherTab(page, 'github-reviews');
  const release = await typeAnswered204(page);
  await goHome(page);
  await openRecipe(page, 'webhook-jira');
  await question(page).getByRole('button', { name: 'Replace with webhook-jira' }).click();
  // The other tab's first edit is of the revision before this tab's text, and meets a 409; once it shows the set as it is, the edit
  // is made again, and taken.
  const channel = bindingForm(other, 'github-reviews').getByRole('textbox', { name: 'Channel', exact: true });
  const stale = other.waitForResponse((r) => r.url().endsWith('/api/change') && r.status() === 409);
  await channel.fill('acme/stale-in-b');
  await stale;
  await expect(other.getByRole('alert')).toContainText('was not applied');
  const edited = other.waitForResponse((r) => r.url().endsWith('/api/change') && r.status() === 200);
  await channel.fill('acme/edited-in-b');
  await edited;
  await release();
  await expect(page.getByRole('alert')).toContainText(notReplaced);
  expect(await serverSet(page), 'the set the server holds').toEqual({ heading: 'Binding github-reviews', channel: 'acme/edited-in-b' });
});

test('a recipe the server refuses, once another tab saved the set, says why, and the alert stays over the screen it then shows', async ({ page, ui }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  await goHome(page);
  const other = await otherTab(page, 'github-reviews');
  await other.locator('[data-key="save-open"]').click();
  await expect(other.locator('[data-key="save-confirm"]')).toHaveText('Save 7 files');
  await other.locator('[data-key="save-confirm"]').click();
  await expect(other.getByRole('banner').getByText('Saved 7 files', { exact: true })).toBeVisible();
  const refused = page.waitForResponse((r) => r.url().endsWith('/api/change') && r.status() === 422);
  await openRecipe(page, 'webhook-jira'); // unedited here: no question, and the server refuses it
  await refused;
  await expect(page.getByRole('heading', { level: 1, name: 'Your set of files' })).toBeVisible();
  await expect(page.locator('[data-key^="recipe:"]')).toHaveCount(0);
  await expect(page.getByRole('alert')).toContainText('The recipe webhook-jira was not used:');
  await expect(page.getByRole('alert')).toContainText('--config');
  await allowRefusal(ui.problems, 422, '/api/change');
});

test("a replacement behind two of this tab's changes, each answered 204, goes through", async ({ page }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  await bindingView(page, 'YAML');
  // Every change of typed text is applied and answered 204; the first is held, so the second waits behind it with the replacement.
  let release = () => {};
  const held = new Promise<void>((resolve) => (release = resolve));
  let changes = 0;
  await page.route('**/api/change', async (route) => {
    if ((route.request().postData() ?? '').includes('"replaceFile"')) {
      if (changes++ === 0) {
        await held;
      }
      await route.fetch();
      await route.fulfill({ status: 204, body: '' });
      return;
    }
    await route.continue();
  });
  const first = page.waitForRequest((r) => r.url().endsWith('/api/change') && (r.postData() ?? '').includes('"replaceFile"'));
  const binding = yamlOf(page, 'binding.yaml');
  await binding.fill((await binding.inputValue()) + '# typed first\n');
  await first;
  await page.locator('[data-key="object:chatconnection.yaml#1"]').click();
  await objectView(page, 'ChatConnection', 'YAML');
  const connection = yamlOf(page, 'chatconnection.yaml');
  await connection.fill((await connection.inputValue()) + '# typed second\n');
  await goHome(page);
  await openRecipe(page, 'webhook-jira');
  await question(page).getByRole('button', { name: 'Replace with webhook-jira' }).click();
  release();
  await expect(page.getByRole('heading', { level: 1, name: 'Binding jira-plans' })).toBeVisible();
  expect(changes, 'the changes of typed text sent').toBe(2);
  await page.unroute('**/api/change');
  await expect(page.getByRole('alert')).toBeHidden();
  expect((await serverSet(page)).heading, 'the Binding of the set the server holds').toBe('Binding jira-plans');
});

// The webhook-linear recipe's objects, and its samples in the order of the index.
const linearBinding = 'Binding/acme-webhooks/linear-plans';
const linearConnection = 'ChatConnection/acme-webhooks/linear';
const linearEvents = ['linear/issue.create', 'linear/issue.update.description', 'linear/issue.update.title', 'linear/comment.create'];

// eventLists is, in one look at the events pane, the events of its first list and of the other examples' box ([] while it is
// closed), by name; whether the others' control is open (null when there is none); the event whose report is shown ('' for none);
// and whether any event says it is expected for this Binding.
async function eventLists(page: Page): Promise<{ first: string[]; others: string[]; othersOpen: string | null; shown: string; expectedWords: boolean }> {
  return page.evaluate(() => {
    const names = (sel: string) => [...document.querySelectorAll(sel)].map((b) => (b as HTMLElement).dataset.key!.replace(/^event:/, ''));
    const toggle = document.querySelector('.events [data-key="toggle-others"]');
    const shown = document.querySelector('.events button.event[aria-expanded="true"]') as HTMLElement | null;
    return {
      first: names('.events .event-list:not(#other-events) button.event'),
      others: names('#other-events button.event'),
      othersOpen: toggle === null ? null : toggle.getAttribute('aria-expanded'),
      shown: shown === null ? '' : shown.dataset.key!.replace(/^event:/, ''),
      expectedWords: [...document.querySelectorAll('.events .event-summary')].some((s) => (s.textContent ?? '').includes('expected for this Binding')),
    };
  });
}

// stateChecks records the checks the page asks for (GET /api/state), each as "<open> <event>", in the order it sends them.
function stateChecks(page: Page): string[] {
  const out: string[] = [];
  page.on('request', (r) => {
    const url = new URL(r.url());
    if (r.method() === 'GET' && url.pathname === '/api/state') {
      out.push(url.searchParams.get('open') + ' ' + url.searchParams.get('event'));
    }
  });
  return out;
}

// openFrom opens the object at place, "<file>#<document>", from the objects row, and waits for the heading of its kind and name and
// for its events pane drawn from its own State.
async function openFrom(page: Page, place: string, heading: string): Promise<void> {
  await page.getByRole('navigation', { name: 'Objects' }).locator(`[data-key="object:${place}"]`).click();
  await expect(page.getByRole('heading', { level: 1, name: new RegExp('^' + heading) })).toBeVisible();
  await expect(page.locator('.events button.event').first()).toBeVisible();
}

test("a webhook connection lists its own Binding's events first, and the others only on request", async ({ page }) => {
  await openRecipe(page, 'webhook-linear');
  await expect(headState(page, 'Works with its example events · 1 value to fill')).toBeVisible();
  await openFrom(page, 'chatconnection.yaml#1', 'ChatConnection linear');
  expect(await eventLists(page)).toEqual({ first: linearEvents, others: [], othersOpen: 'false', shown: '', expectedWords: false });
  const toggle = page.locator('[data-key="toggle-others"]');
  await expect(toggle).toHaveText('Other example events (9)');
  await toggle.click();
  const open = await eventLists(page);
  expect(open.first, 'the first list, the others open').toEqual(linearEvents);
  expect(open.others[0]).toBe('github/pull_request.opened');
  expect(open.others, 'the others').toHaveLength(9);
  expect(open.others.filter((n) => n.startsWith('linear/')), 'the others of Linear').toEqual([]);
  // One of the first, chosen with the others open: closing the others leaves its report.
  await page.locator('[data-key="event:linear/issue.update.title"]').click();
  await ranAndDrawn(page, 'linear/issue.update.title');
  await toggle.click();
  expect(await eventLists(page)).toEqual({ first: linearEvents, others: [], othersOpen: 'false', shown: 'linear/issue.update.title', expectedWords: false });
  // One of the others: the box stays open while its report is shown, and closing it closes the report.
  await toggle.click();
  await page.locator('[data-key="event:jira/issue_created"]').click();
  await ranAndDrawn(page, 'jira/issue_created');
  await expect(page.getByRole('region', { name: 'Report of jira/issue_created' }).getByRole('heading', { name: 'Decode: what the connection read from the event' })).toBeVisible();
  expect(await eventLists(page)).toMatchObject({ first: linearEvents, othersOpen: 'true', shown: 'jira/issue_created', expectedWords: false });
  await toggle.click();
  expect(await eventLists(page)).toEqual({ first: linearEvents, others: [], othersOpen: 'false', shown: '', expectedWords: false });
  // The person's own event is of the first list.
  await tryOwn(page, 'webhook', '{"type":"Issue"}', 'Linear-Event: Issue');
  await ranAndDrawn(page, 'your event');
  expect(await eventLists(page)).toEqual({ first: [...linearEvents, 'own'], others: [], othersOpen: 'false', shown: 'own', expectedWords: false });
});

test('a Binding and a connection each keep the event chosen on them, its report closed if it was, with one check for each object opened', async ({ page }) => {
  await openRecipe(page, 'webhook-linear');
  await expect(headState(page, 'Works with its example events · 1 value to fill')).toBeVisible();
  await ranAndDrawn(page, 'linear/issue.create');
  await page.locator('[data-key="toggle-others"]').click();
  await page.locator('[data-key="event:jira/issue_created"]').click();
  await ranAndDrawn(page, 'jira/issue_created');
  const checks = stateChecks(page);
  await openFrom(page, 'chatconnection.yaml#1', 'ChatConnection linear');
  await page.locator('[data-key="event:linear/issue.update.title"]').click();
  await ranAndDrawn(page, 'linear/issue.update.title');
  // Back on the Binding: the event chosen there, with the other examples open for it, and the route of it.
  await openFrom(page, 'binding.yaml#1', 'Binding linear-plans');
  await ranAndDrawn(page, 'jira/issue_created');
  expect(await eventLists(page)).toMatchObject({ othersOpen: 'true', shown: 'jira/issue_created' });
  await expect(routeOf(page)).toHaveAccessibleName('The way of jira/issue_created');
  // Back on the connection: its own, whose report is then closed.
  await openFrom(page, 'chatconnection.yaml#1', 'ChatConnection linear');
  await ranAndDrawn(page, 'linear/issue.update.title');
  await page.getByRole('region', { name: 'Report of linear/issue.update.title' }).getByRole('button', { name: 'Close the report', exact: true }).click();
  await expect(page.getByRole('region', { name: /^Report of / })).toHaveCount(0);
  await openFrom(page, 'binding.yaml#1', 'Binding linear-plans');
  await ranAndDrawn(page, 'jira/issue_created');
  await openFrom(page, 'chatconnection.yaml#1', 'ChatConnection linear');
  expect(await eventLists(page), 'the connection, its report closed').toEqual({
    first: linearEvents, others: [], othersOpen: 'false', shown: '', expectedWords: false,
  });
  await expect(page.getByRole('region', { name: /^Report of / })).toHaveCount(0);
  // The backend's check comes after every check of the objects before it: none is asked twice.
  await page.getByRole('navigation', { name: 'Objects' }).locator('[data-key="object:agentbackend.yaml#1"]').click();
  await expect.poll(() => checks.at(-1)).toBe('AgentBackend/acme-webhooks/linear-agent ');
  expect(checks).toEqual([
    linearConnection + ' ',
    linearConnection + ' linear/issue.update.title',
    linearBinding + ' jira/issue_created',
    linearConnection + ' linear/issue.update.title',
    linearBinding + ' jira/issue_created',
    linearConnection + ' linear/issue.update.title',
    'AgentBackend/acme-webhooks/linear-agent ',
  ]);
});

// Choosing the event already shown keeps its report open: only the report's own Close the report closes it, and the focus goes back to
// the event, which opens it again.
test('choosing the event shown keeps its report open, and only Close the report closes it', async ({ page }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  const name = 'github/pull_request.draft';
  const event = page.locator(`[data-key="event:${name}"]`);
  const report = page.getByRole('region', { name: 'Report of ' + name });
  await event.click();
  await ranAndDrawn(page, name);
  for (let i = 0; i < 2; i++) {
    await event.click();
    await expect(report).toBeVisible();
    await expect(event).toHaveAttribute('aria-expanded', 'true');
  }
  await report.getByRole('button', { name: 'Close the report', exact: true }).click();
  await expect(page.getByRole('region', { name: /^Report of / })).toHaveCount(0);
  await expect(event).toHaveAttribute('aria-expanded', 'false');
  await expect(event).toBeFocused();
  await event.click();
  await ranAndDrawn(page, name);
  await expect(event).toHaveAttribute('aria-expanded', 'true');
});

test('a set that takes the place of another keeps none of the events chosen on it', async ({ page }) => {
  await openRecipe(page, 'webhook-linear');
  await expect(headState(page, 'Works with its example events · 1 value to fill')).toBeVisible();
  await page.locator('[data-key="toggle-others"]').click();
  await page.locator('[data-key="event:jira/issue_created"]').click();
  await ranAndDrawn(page, 'jira/issue_created');
  await openFrom(page, 'chatconnection.yaml#1', 'ChatConnection linear');
  await page.locator('[data-key="event:linear/comment.create"]').click();
  await ranAndDrawn(page, 'linear/comment.create');
  // The same recipe again: the same files, places and IDs.
  await goHome(page);
  const checks = stateChecks(page);
  await openRecipe(page, 'webhook-linear');
  await expect(page.getByRole('heading', { level: 1, name: 'Binding linear-plans' })).toBeVisible();
  await ranAndDrawn(page, 'linear/issue.create');
  expect(await eventLists(page)).toMatchObject({ othersOpen: 'false', shown: 'linear/issue.create' });
  await openFrom(page, 'chatconnection.yaml#1', 'ChatConnection linear');
  expect(await eventLists(page)).toEqual({ first: linearEvents, others: [], othersOpen: 'false', shown: '', expectedWords: false });
  expect(checks.at(-1)).toBe(linearConnection + ' ');
});

test('an event chosen on an object never shows on another that takes its name or its place', async ({ page }) => {
  await openRecipe(page, 'webhook-linear');
  await expect(headState(page, 'Works with its example events · 1 value to fill')).toBeVisible();
  // binding.yaml holds the Binding, then connections that no Binding uses, named as each step needs.
  const text = await recipeText('webhook-linear', 'chatconnection.yaml');
  const connection = (name: string) => text.replace('name: linear,', `name: ${name},`);
  await bindingView(page, 'YAML');
  const yaml = yamlOf(page, 'binding.yaml');
  const binding = await yaml.inputValue();
  // The connections opened below are webhook connections, which open in their form: their YAML view is chosen once, here.
  await openFrom(page, 'chatconnection.yaml#1', 'ChatConnection linear');
  await objectView(page, 'ChatConnection', 'YAML');
  const nav = page.getByRole('navigation', { name: 'Objects' });
  // fill makes binding.yaml the Binding and the connections names, from the Binding's YAML, and waits for the objects of it.
  const fill = async (names: string[]) => {
    await openFrom(page, 'binding.yaml#1', 'Binding linear-plans');
    await yaml.fill([binding, ...names.map(connection)].join('\n---\n'));
    // Each document by its place: with no route (two connections of one name do not load) the band lists the connections first.
    await expect(nav.locator('[data-key^="object:binding.yaml#"]')).toHaveCount(1 + names.length);
    for (const [i, n] of ['linear-plans', ...names].entries()) {
      await expect(nav.locator(`[data-key="object:binding.yaml#${i + 1}"]`)).toHaveText(new RegExp('\\b' + n + '\\b'));
    }
  };
  // choose chooses event on the connection open, which runs on no Binding.
  const choose = async (event: string) => {
    await page.locator(`[data-key="event:${event}"]`).click();
    await expect(page.getByRole('region', { name: 'Report of ' + event })).toBeVisible();
  };
  const checks = stateChecks(page);
  // firstVisit opens the connection called name at place, and finds it as on a first visit: no event asked for, none shown.
  const firstVisit = async (place: string, name: string) => {
    await openFrom(page, place, 'ChatConnection ' + name);
    expect(await eventLists(page), name + ' at ' + place).toMatchObject({ shown: '' });
    expect(checks.at(-1), 'the check of ' + name).toBe('ChatConnection/acme-webhooks/' + name + ' ');
  };

  // one and two swap names: each document keeps its place and takes the other's ID.
  await fill(['one', 'two']);
  await openFrom(page, 'binding.yaml#2', 'ChatConnection one');
  await choose('linear/comment.create');
  await openFrom(page, 'binding.yaml#3', 'ChatConnection two');
  await choose('jira/issue_created');
  await fill(['two', 'one']);
  await firstVisit('binding.yaml#2', 'two');
  await firstVisit('binding.yaml#3', 'one');

  // one, last, is chosen on; two goes, and three comes after one, at the place one had.
  await choose('linear/comment.create');
  await fill(['one', 'three']);
  await firstVisit('binding.yaml#3', 'three');

  // one is chosen on and goes, three moves to its place, and later takes its name.
  await openFrom(page, 'binding.yaml#2', 'ChatConnection one');
  await choose('linear/comment.create');
  await fill(['three']);
  await fill(['one']);
  await firstVisit('binding.yaml#2', 'one');

  // one is chosen on, and another document named one comes before it, at its place.
  await choose('linear/comment.create');
  await fill(['one', 'one']);
  await firstVisit('binding.yaml#2', 'one');

  // one, open and chosen on, goes while it is open: three, which moves to its place, opens as on a first visit.
  await fill(['one', 'three']);
  await openFrom(page, 'binding.yaml#2', 'ChatConnection one');
  await choose('linear/comment.create');
  await yaml.fill([binding, connection('three')].join('\n---\n'));
  await expect(page.getByRole('heading', { level: 1, name: /^ChatConnection three/ })).toBeVisible();
  await expect.poll(() => checks.at(-1)).toBe('ChatConnection/acme-webhooks/three ');
  await expect(page.locator('.events button.event').first()).toBeVisible();
  await expect(page.getByRole('region', { name: /^Report of / })).toHaveCount(0);

  // And three goes while it is open, chosen on: the Binding, first in its file, opens as on a first visit.
  await choose('linear/comment.create');
  await yaml.fill(binding);
  await expect(page.getByRole('heading', { level: 1, name: /^Binding linear-plans/ })).toBeVisible();
  await ranAndDrawn(page, 'linear/issue.create');
  await expect(routeOf(page)).toHaveAccessibleName('The way of linear/issue.create');
});

test('an event kept for an object that no longer lists it when it is opened again is dropped, as on a first visit', async ({ page }) => {
  await openRecipe(page, 'webhook-linear');
  await expect(headState(page, 'Works with its example events · 1 value to fill')).toBeVisible();
  await page.locator('[data-key="toggle-others"]').click();
  await page.locator('[data-key="event:jira/issue_created"]').click();
  await ranAndDrawn(page, 'jira/issue_created');
  // While the files do not load the Binding's platform is not known, and it lists only the samples expected for it.
  await openFrom(page, 'chatconnection.yaml#1', 'ChatConnection linear');
  await objectView(page, 'ChatConnection', 'YAML');
  const yaml = yamlOf(page, 'chatconnection.yaml');
  const text = await yaml.inputValue();
  await yaml.fill(text.replace('  platform: webhook\n', '  platform: webhook\n  unknown: 1\n'));
  await expect(page.getByRole('group', { name: 'No result' })).toBeVisible();
  const checks = stateChecks(page);
  await openFrom(page, 'binding.yaml#1', 'Binding linear-plans');
  expect(checks).toEqual([linearBinding + ' jira/issue_created']);
  // The recipe's samples are its kept events, listed as kept, not as samples expected for this Binding.
  expect(await eventLists(page)).toEqual({ first: linearEvents, others: [], othersOpen: null, shown: '', expectedWords: false });
  await openFrom(page, 'chatconnection.yaml#1', 'ChatConnection linear');
  await yaml.fill(text);
  await expect(page.getByRole('group', { name: 'No result' })).toHaveCount(0);
  await openFrom(page, 'binding.yaml#1', 'Binding linear-plans');
  await ranAndDrawn(page, 'linear/issue.create');
  expect(await eventLists(page)).toMatchObject({ othersOpen: 'false', shown: 'linear/issue.create' });
});

// listScroll is, in one look at the page, the scroll of the events list that scrolls (the other examples' box, else the one list;
// -1 for none), the page's scroll, and whether the row of the event shown is within what the box shows, to a pixel.
async function listScroll(page: Page): Promise<{ list: number; page: number; rowInBox: boolean }> {
  return page.evaluate(() => {
    const box = document.getElementById('other-events') ?? document.querySelector('.event-list[data-key="events"]');
    const row = document.querySelector('.events button.event[aria-expanded="true"]');
    let rowInBox = false;
    if (box !== null && row !== null) {
      const b = box.getBoundingClientRect();
      const r = row.getBoundingClientRect();
      rowInBox = r.top >= b.top - 1 && r.bottom <= b.bottom + 1; // a row may end a fraction of a pixel past the box
    }
    return { list: box === null ? -1 : box.scrollTop, page: window.scrollY, rowInBox };
  });
}

// chooseLast scrolls the list that scrolls, list, to its last event and chooses it, and returns its name and how the page then is.
async function chooseLast(page: Page, list: ReturnType<Page['locator']>): Promise<{ name: string; before: Awaited<ReturnType<typeof listScroll>> }> {
  const last = list.locator('button.event').last();
  await last.scrollIntoViewIfNeeded();
  const name = (await last.getAttribute('data-key'))!.replace(/^event:/, '');
  await last.click();
  await ranAndDrawn(page, name);
  const before = await listScroll(page);
  expect(before.list, 'the list scrolled to its last event').toBeGreaterThan(0);
  expect(before.rowInBox, 'the event chosen in its box').toBe(true);
  return { name, before };
}

// comeBack opens the object called id at place, holding its State until the page is measured with the object open and its State not
// drawn yet, and returns how the page is then, and once that State is drawn with the report of name.
async function comeBack(page: Page, id: string, place: string, name: string): Promise<{ at: Awaited<ReturnType<typeof listScroll>>; after: Awaited<ReturnType<typeof listScroll>> }> {
  let release = () => {};
  const held = new Promise<void>((done) => { release = done; });
  const of = (url: URL) => url.pathname === '/api/state' && url.searchParams.get('open') === id;
  await page.route(of, async (route) => {
    await held;
    await route.continue();
  });
  await page.getByRole('navigation', { name: 'Objects' }).locator(`[data-key="object:${place}"]`).click();
  await expect(page.locator('.events').getByText('Checking…', { exact: true })).toBeVisible();
  const at = await listScroll(page);
  release();
  await ranAndDrawn(page, name);
  await page.unroute(of);
  return { at, after: await listScroll(page) };
}

test('the list that scrolls keeps its scroll when its object is opened again, and the page does not move', async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 900 });
  // The other examples' box of the Linear connection.
  await openRecipe(page, 'webhook-linear');
  await expect(headState(page, 'Works with its example events · 1 value to fill')).toBeVisible();
  await openFrom(page, 'chatconnection.yaml#1', 'ChatConnection linear');
  await page.locator('[data-key="toggle-others"]').click();
  const others = await chooseLast(page, page.locator('#other-events'));
  await openFrom(page, 'binding.yaml#1', 'Binding linear-plans');
  const second = await comeBack(page, linearConnection, 'chatconnection.yaml#1', others.name);
  expect(second.after, 'the second list, back on the connection').toEqual({ list: others.before.list, page: second.at.page, rowInBox: true });

  // The one list of a connection none of whose Bindings a sample names, and that reads no header a sample marks read.
  await goHome(page);
  await openRecipe(page, 'webhook-jira');
  await expect(page.getByRole('heading', { level: 1, name: 'Binding jira-plans' })).toBeVisible();
  await bindingView(page, 'YAML');
  const yaml = yamlOf(page, 'binding.yaml');
  await yaml.fill((await yaml.inputValue()).replace('name: jira-plans,', 'name: plans,'));
  await expect(page.getByRole('heading', { level: 1, name: /^Binding plans/ })).toBeVisible();
  await openFrom(page, 'chatconnection.yaml#1', 'ChatConnection jira');
  const one = await chooseLast(page, page.locator('.event-list[data-key="events"]'));
  await openFrom(page, 'binding.yaml#1', 'Binding plans');
  const flat = await comeBack(page, 'ChatConnection/acme-webhooks/jira', 'chatconnection.yaml#1', one.name);
  expect(flat.after, 'the one list, back on the connection').toEqual({ list: one.before.list, page: flat.at.page, rowInBox: true });
});

test('a scroll of the list made after its object is opened again stays over a check', async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 900 });
  await openRecipe(page, 'webhook-linear');
  await expect(headState(page, 'Works with its example events · 1 value to fill')).toBeVisible();
  await openFrom(page, 'chatconnection.yaml#1', 'ChatConnection linear');
  await page.locator('[data-key="toggle-others"]').click();
  const others = await chooseLast(page, page.locator('#other-events'));
  await openFrom(page, 'binding.yaml#1', 'Binding linear-plans');
  await comeBack(page, linearConnection, 'chatconnection.yaml#1', others.name);
  // Scrolled back to its top, the box stays there over the check of an event chosen in it.
  await page.evaluate(() => { document.getElementById('other-events')!.scrollTop = 0; });
  await page.locator('[data-key="event:github/pull_request.opened"]').click();
  await ranAndDrawn(page, 'github/pull_request.opened');
  expect((await listScroll(page)).list, 'the box after the check').toBe(0);
});

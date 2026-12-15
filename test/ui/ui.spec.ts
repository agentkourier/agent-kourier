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
import { test as base, expect, type Page } from '@playwright/test';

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
// provokes a refusal on purpose (a 412 or 422 from the page's API) must allow that one error by name; none does yet.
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
      let server: Server | null = null;
      let ended = '';
      try {
        await watch(page, problems);
        server = await startServer(dir);
        await openPage(page, server.address);
        await use({ dir, problems });
      } finally {
        ended = server === null ? '' : await server.stop();
        await rm(parent, { recursive: true, force: true });
      }
      expect(problems, 'what the page reported').toEqual([]);
      expect(ended, `how agent-kourier ui ended after SIGTERM; stderr: ${scrub(server?.stderr() ?? '')}`).toBe('exit 0');
    },
    { auto: true },
  ],
});

// yamlOf is the YAML view of file: a text area named for it.
function yamlOf(page: Page, file: string) {
  return page.getByRole('textbox', { name: 'YAML of ' + file });
}

// headState is the header's text for a State, as exact text in the page's banner.
function headState(page: Page, text: string) {
  return page.getByRole('banner').getByText(text, { exact: true });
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
  await expect(yamlOf(page, 'binding.yaml')).toBeVisible();
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
});

test('an edit in the YAML view makes one example event miss, and the header says so', async ({ page }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  // The comment trigger takes action created, which the sample comment carries; asked for edited, it misses.
  const from = "action: '^created$'";
  const yaml = yamlOf(page, 'binding.yaml');
  const text = await yaml.inputValue();
  expect(text.split(from).length - 1, `how many times binding.yaml holds ${from}`).toBe(1);
  await yaml.fill(text.replace(from, () => "action: '^edited$'")); // a function: in a replacement string, $' is a pattern
  await expect(headState(page, '1 of 3 example events not as expected')).toBeVisible();
  await expect(headState(page, 'Changed, not saved')).toBeVisible();
  await expect(page.locator('[data-key="event:github/issue_comment.mention"]')).toContainText('not as expected');
});

test("a save writes the files, and the files on disk are the page's text", async ({ page, ui }) => {
  await openRecipe(page, 'webhook-github');
  await expect(headState(page, 'No problem, 3 example events as expected')).toBeVisible();
  await expect(headState(page, 'Changed, not saved')).toBeVisible(); // the directory does not exist yet
  // The page's text of each file: open each object, and read its file's YAML view, named "YAML of <file>".
  const texts = new Map<string, string>();
  for (const object of await page.getByRole('navigation', { name: 'Objects' }).locator('[data-key^="object:"]').all()) {
    await object.click();
    const yaml = page.getByRole('textbox', { name: /^YAML of / });
    const file = ((await yaml.getAttribute('aria-label')) ?? '').slice('YAML of '.length);
    texts.set(file, await yaml.inputValue());
  }
  const names = [...texts.keys()].sort();
  expect(names).toEqual(['agentbackend.yaml', 'binding.yaml', 'chatconnection.yaml']);
  await page.locator('[data-key="save-open"]').click();
  await expect(page.getByRole('region', { name: 'Save to the directory' })).toBeVisible();
  const confirm = page.locator('[data-key="save-confirm"]');
  await expect(confirm).toHaveText('Save 3 files'); // once the preview is in: one per file, all new
  await confirm.click();
  await expect(headState(page, 'Saved')).toBeVisible();
  await expect(page.getByRole('region', { name: 'Save to the directory' })).toBeHidden();
  expect((await readdir(ui.dir)).sort(), 'the files in the directory, and no temporary file').toEqual(names);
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
  await expect(headState(page, 'No problem')).toBeVisible();
});

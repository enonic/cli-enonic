const { test } = require('node:test');
const assert = require('node:assert/strict');
const { execFileSync } = require('node:child_process');
const { mkdtempSync, rmSync } = require('node:fs');
const { tmpdir } = require('node:os');
const path = require('node:path');
const { log } = require('./libs/environment.cjs');
const { COMMAND, SANDBOX_COMMAND, FLAG, XP_VERSION, COMMAND_TIMEOUT_MS } = require('./libs/constants.cjs');

const binary = path.resolve(process.env.ENONIC_TEST_BINARY);

const SANDBOX_NAME = 'SmokeBox';

test('sandbox commands', async (t) => {
    const home = mkdtempSync(path.join(tmpdir(), 'enonic-cli-test-'));
    t.after(() => rmSync(home, { recursive: true, force: true, maxRetries: 3 }));

    function sandbox(...args) {
        log(`enonic ${COMMAND.SANDBOX} ${args.join(' ')}`);
        return execFileSync(binary, [COMMAND.SANDBOX, ...args], {
            env: { ...process.env, ENONIC_CLI_HOME_PATH: home },
            encoding: 'utf8',
            stdio: ['ignore', 'pipe', 'inherit'],
            timeout: COMMAND_TIMEOUT_MS,
        }).trim();
    }

    await t.test('list starts empty in a fresh CLI home', () => {
        assert.equal(sandbox(SANDBOX_COMMAND.LIST), '');
    });

    await t.test('create --all registers the named sandbox with the requested XP version', () => {
        sandbox(SANDBOX_COMMAND.CREATE, FLAG.ALL, FLAG.VERSION, XP_VERSION, FLAG.FORCE, FLAG.SKIP_TEMPLATE, FLAG.SKIP_START,
            SANDBOX_NAME);
        const expected = new RegExp(`^${SANDBOX_NAME} \\([\\w-]+-sdk-${XP_VERSION.replaceAll('.', '\\.')}\\)$`);
        assert.match(sandbox(SANDBOX_COMMAND.LIST), expected);
    });

    await t.test('delete removes the sandbox from the list', () => {
        sandbox(SANDBOX_COMMAND.DELETE, FLAG.FORCE, SANDBOX_NAME);
        assert.equal(sandbox(SANDBOX_COMMAND.LIST), '');
    });
});

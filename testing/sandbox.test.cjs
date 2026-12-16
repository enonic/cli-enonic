const { test } = require('node:test');
const assert = require('node:assert/strict');
const { spawnSync } = require('node:child_process');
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
        const command = `enonic ${COMMAND.SANDBOX} ${args.join(' ')}`;
        log(command);
        const result = spawnSync(binary, [COMMAND.SANDBOX, ...args], {
            env: { ...process.env, ENONIC_CLI_HOME_PATH: home },
            encoding: 'utf8',
            stdio: ['ignore', 'pipe', 'pipe'],
            timeout: COMMAND_TIMEOUT_MS,
        });
        if (result.stderr) {
            process.stderr.write(result.stderr);
        }
        if (result.error || result.status !== 0) {
            const reason = result.error?.message ?? `exit code ${result.status}`;
            throw new Error(`"${command}" failed (${reason})\n${result.stderr}`);
        }
        return result.stdout.trim();
    }

    await t.test('list starts empty in a fresh CLI home', () => {
        assert.equal(sandbox(SANDBOX_COMMAND.LIST), '');
    });

    let created = false;
    await t.test('create --all registers the named sandbox with the requested XP version', () => {
        sandbox(SANDBOX_COMMAND.CREATE, FLAG.ALL, FLAG.VERSION, XP_VERSION, FLAG.FORCE, FLAG.SKIP_TEMPLATE, FLAG.SKIP_START,
            SANDBOX_NAME);
        created = true;
        const expected = new RegExp(`^${SANDBOX_NAME} \\([\\w-]+-sdk-${XP_VERSION.replaceAll('.', '\\.')}\\)$`);
        assert.match(sandbox(SANDBOX_COMMAND.LIST), expected);
    });

    await t.test('delete removes the sandbox from the list', { skip: !created && 'the sandbox was not created' }, () => {
        sandbox(SANDBOX_COMMAND.DELETE, FLAG.FORCE, SANDBOX_NAME);
        assert.equal(sandbox(SANDBOX_COMMAND.LIST), '');
    });
});

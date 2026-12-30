const { test } = require('node:test');
const assert = require('node:assert/strict');
const { createCliHome, removeCliHome, runCli } = require('./libs/cli.cjs');
const { COMMAND, SANDBOX_COMMAND, FLAG, XP_VERSION } = require('./libs/constants.cjs');

const SANDBOX_NAME = 'SmokeBox';

test('sandbox commands', async (t) => {
    const home = createCliHome();
    t.after(() => removeCliHome(home));

    const sandbox = (...args) => runCli(home, COMMAND.SANDBOX, ...args);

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

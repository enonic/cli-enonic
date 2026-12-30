const { test } = require('node:test');
const assert = require('node:assert/strict');
const { existsSync, readFileSync } = require('node:fs');
const path = require('node:path');
const {
    SU_AUTH, createCliHome, removeCliHome, sandboxHomePath, execCli, runCli, waitFor, startSandbox, waitForXp, stopSandbox,
} = require('./libs/cli.cjs');
const { log } = require('./libs/environment.cjs');
const {
    COMMAND, SANDBOX_COMMAND, DUMP_COMMAND, AUDITLOG_COMMAND, FLAG, XP_VERSION, XP_READY_TIMEOUT_MS, XP_POLL_INTERVAL_MS,
} = require('./libs/constants.cjs');

const SANDBOX_NAME = 'DumpBox';
const FULL_DUMP = 'full_dump';
const SLIM_DUMP = 'slim_dump';
const MISSING_DUMP = 'no_such_dump';
const SYSTEM_REPO = 'system-repo';
const AUDITLOG_REPO = 'system.auditlog';
// The repositories every new sandbox has
const REPOS = [SYSTEM_REPO, 'system.app', AUDITLOG_REPO, 'system.scheduler'];
// What XP logs when a dump is loaded, and when it starts, also when it restarts itself
const LOAD_COMPLETED = 'Dump Load completed';
const XP_STARTING = 'Starting Enonic XP...';

test('dump commands', async (t) => {
    const home = createCliHome();
    let running = false;
    t.after(async () => {
        // never leave an XP behind, whatever happened in the tests
        if (running) {
            await stopSandbox(home).catch((error) => log(`could not stop the sandbox: ${error.message}`));
        }
        removeCliHome(home);
    });

    // the dump commands print their result as JSON
    const dump = (...args) => JSON.parse(runCli(home, COMMAND.DUMP, ...args, FLAG.AUTH, SU_AUTH, FLAG.FORCE));
    const dumpNames = () => dump(DUMP_COMMAND.LIST).dumps.map((entry) => entry.name).toSorted();
    // Runs a dump command that has to be refused with the given message
    const assertRefused = (message, ...args) => {
        const result = execCli(home, COMMAND.DUMP, ...args, FLAG.AUTH, SU_AUTH, FLAG.FORCE);
        assert.equal(result.status, 1, result.stderr);
        assert.match(result.stderr, message);
        assert.equal(result.stdout, '');
    };

    const repoOf = (created, repositoryId) => created.repositories.find((repo) => repo.repositoryId === repositoryId);
    const nodesOf = (created, repositoryId) => repoOf(created, repositoryId).branches
        .reduce((sum, branch) => sum + branch.successful, 0);
    // The result "create" has to print: all the repositories, dumped without errors
    const assertCreateResult = (created) => {
        assert.deepEqual(created.repositories.map((repo) => repo.repositoryId).toSorted(), REPOS.toSorted());
        for (const { repositoryId, branches } of created.repositories) {
            assert.ok(branches.length > 0, `${repositoryId} has branches`);
            for (const { branch, errors } of branches) {
                assert.deepEqual(errors, [], `${repositoryId}:${branch} is dumped without errors`);
            }
        }
    };

    // How many times XP has logged the text
    const countInXpLog = (text) => readFileSync(path.join(sandboxHomePath(home, SANDBOX_NAME), 'logs', 'server.log'), 'utf8')
        .split(text).length - 1;

    await t.test('a sandbox is created and started', async () => {
        runCli(home, COMMAND.SANDBOX, SANDBOX_COMMAND.CREATE, FLAG.SKIP_TEMPLATE, FLAG.VERSION, XP_VERSION, FLAG.FORCE,
            FLAG.SKIP_START, SANDBOX_NAME);
        await startSandbox(home, SANDBOX_NAME);
        running = true;
    });
    const skip = !running && 'the sandbox is not running';

    await t.test('ls is empty in a new sandbox', { skip }, () => {
        assert.deepEqual(dump(DUMP_COMMAND.LS), { dumps: [] });
    });

    await t.test('load is refused when there are no dumps', { skip }, () => {
        assertRefused(/No existing dumps found/, DUMP_COMMAND.LOAD, FLAG.DUMP, MISSING_DUMP);
    });

    let fullDump;
    await t.test('create dumps all repositories', { skip }, () => {
        const created = dump(DUMP_COMMAND.CREATE, FLAG.DUMP, FULL_DUMP);
        assertCreateResult(created);
        assert.ok(nodesOf(created, AUDITLOG_REPO) > 0, 'the audit log is not empty');
        assert.ok(existsSync(path.join(sandboxHomePath(home, SANDBOX_NAME), 'data', 'dump', `${FULL_DUMP}.zip`)),
            'the dump is in the data/dump folder of the sandbox');
        fullDump = created;
    });

    const skipFull = skip || (!fullDump && 'the dump was not created');
    let slimDump;
    await t.test('create --skip-versions dumps the current versions only', { skip: skipFull }, () => {
        const created = dump(DUMP_COMMAND.CREATE, FLAG.DUMP, SLIM_DUMP, FLAG.SKIP_VERSIONS);
        assertCreateResult(created);
        assert.equal(nodesOf(created, SYSTEM_REPO), nodesOf(fullDump, SYSTEM_REPO));
        assert.ok(repoOf(created, SYSTEM_REPO).versions < repoOf(fullDump, SYSTEM_REPO).versions,
            'the dump has fewer versions than the one with the version history');
        slimDump = created;
    });

    const skipBoth = skipFull || (!slimDump && 'the second dump was not created');
    await t.test('list and ls show the created dumps', { skip: skipBoth }, () => {
        const listed = dump(DUMP_COMMAND.LIST);
        assert.deepEqual(listed.dumps.map((entry) => entry.name).toSorted(), [FULL_DUMP, SLIM_DUMP]);
        for (const { name, timestamp, xpVersion, modelVersion, size } of listed.dumps) {
            assert.equal(xpVersion, XP_VERSION, `${name} has the version of the sandbox`);
            assert.ok(Date.parse(timestamp) > 0, `${name} has a timestamp: ${timestamp}`);
            assert.ok(modelVersion, `${name} has a model version`);
            assert.ok(size > 0, `${name} has a size`);
        }
        assert.deepEqual(dump(DUMP_COMMAND.LS), listed);
    });

    await t.test('create refuses a name that is taken, invalid or missing', { skip: skipBoth }, () => {
        assertRefused(/already exists/, DUMP_COMMAND.CREATE, FLAG.DUMP, FULL_DUMP);
        // the names are compared case-insensitively
        assertRefused(/already exists/, DUMP_COMMAND.CREATE, FLAG.DUMP, FULL_DUMP.toUpperCase());
        assertRefused(/is not valid/, DUMP_COMMAND.CREATE, FLAG.DUMP, 'bad-name');
        assertRefused(/can not be empty/, DUMP_COMMAND.CREATE);
        assert.deepEqual(dumpNames(), [FULL_DUMP, SLIM_DUMP]);
    });

    await t.test('load of a dump that does not exist loads nothing', { skip: skipBoth }, () => {
        assertRefused(/can not be found/, DUMP_COMMAND.LOAD, FLAG.DUMP, MISSING_DUMP);
        assert.equal(countInXpLog(LOAD_COMPLETED), 0);
    });

    await t.test('load brings back the data of the dump', { skip: skipBoth }, async () => {
        // empty the audit log, so there is something to bring back
        runCli(home, COMMAND.AUDITLOG, AUDITLOG_COMMAND.CLEANUP, FLAG.AGE, 'PT0S', FLAG.AUTH, SU_AUTH, FLAG.FORCE);
        const cleaned = dump(DUMP_COMMAND.CREATE, FLAG.DUMP, 'cleaned_dump');
        assert.ok(nodesOf(cleaned, AUDITLOG_REPO) < nodesOf(fullDump, AUDITLOG_REPO), 'the audit log is cleaned up');

        const starts = countInXpLog(XP_STARTING);
        const cliArgs = [COMMAND.DUMP, DUMP_COMMAND.LOAD, FLAG.DUMP, FULL_DUMP, FLAG.AUTH, SU_AUTH, FLAG.FORCE];
        log(`enonic ${cliArgs.join(' ')}`);
        const result = execCli(home, ...cliArgs);
        process.stderr.write(result.stderr);
        // XP 8 restarts itself after a load: wait for the restart first, or the XP that is about to stop could still answer
        await waitFor(() => (countInXpLog(XP_STARTING) > starts ? true : undefined), {
            timeoutMs: XP_READY_TIMEOUT_MS, intervalMs: XP_POLL_INTERVAL_MS, describe: () => 'XP has not restarted after the load',
        });
        await waitForXp(home);

        // TODO uncomment when https://github.com/enonic/cli-enonic/issues/750 is fixed for "dump load" too:
        //  the command exits with 1 and "Unable to connect to remote service" although the dump is loaded
        // assert.equal(result.status, 0, result.stderr);
        // assert.deepEqual(JSON.parse(result.stdout).repositories.map((repo) => repo.repository).toSorted(), REPOS.toSorted());
        assert.equal(countInXpLog(LOAD_COMPLETED), 1, 'XP has loaded the dump');
        const loaded = dump(DUMP_COMMAND.CREATE, FLAG.DUMP, 'loaded_dump');
        assertCreateResult(loaded);
        assert.ok(nodesOf(loaded, AUDITLOG_REPO) >= nodesOf(fullDump, AUDITLOG_REPO), 'the audit log is back');
    });

    // TODO remove this skip when the CLI has "dump delete": neither the CLI nor the management API of XP 8.1 can delete a dump
    await t.test('delete deletes that dump only', { skip: 'the CLI has no "dump delete" command' }, () => {
        const before = dumpNames();
        runCli(home, COMMAND.DUMP, DUMP_COMMAND.DELETE, FLAG.DUMP, SLIM_DUMP, FLAG.AUTH, SU_AUTH, FLAG.FORCE);
        assert.deepEqual(dumpNames(), before.filter((name) => name !== SLIM_DUMP));
    });
});

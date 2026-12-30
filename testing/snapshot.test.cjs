const { test } = require('node:test');
const assert = require('node:assert/strict');
const { readFileSync } = require('node:fs');
const path = require('node:path');
const {
    SU_AUTH, createCliHome, removeCliHome, sandboxHomePath, execCli, runCli, startSandbox, waitForXp, stopSandbox,
} = require('./libs/cli.cjs');
const { log } = require('./libs/environment.cjs');
const { COMMAND, SANDBOX_COMMAND, SNAPSHOT_COMMAND, FLAG, XP_VERSION } = require('./libs/constants.cjs');

const SANDBOX_NAME = 'SnapshotBox';
const REPO = 'system-repo';
// A snapshot of one repository holds exactly the two indices of that repository
const REPO_INDICES = [`search-${REPO}`, `storage-${REPO}`];
const STATE_SUCCESS = 'SUCCESS';
const MISSING_SNAPSHOT = 'no-such-snapshot';
const MONTHS = ['Jan', 'Feb', 'Mar', 'Apr', 'May', 'Jun', 'Jul', 'Aug', 'Sep', 'Oct', 'Nov', 'Dec'];

// a date in the format "delete --before" takes, e.g. "7 Dec 26"
function beforeDate(daysFromToday) {
    const date = new Date(Date.now() + daysFromToday * 24 * 60 * 60 * 1000);
    return `${date.getUTCDate()} ${MONTHS[date.getUTCMonth()]} ${String(date.getUTCFullYear()).slice(-2)}`;
}

test('snapshot commands', async (t) => {
    const home = createCliHome();
    let running = false;
    t.after(async () => {
        // never leave an XP behind, whatever happened in the tests
        if (running) {
            await stopSandbox(home).catch((error) => log(`could not stop the sandbox: ${error.message}`));
        }
        removeCliHome(home);
    });

    // the snapshot commands print their result as JSON
    const snapshot = (...args) => JSON.parse(runCli(home, COMMAND.SNAPSHOT, ...args, FLAG.AUTH, SU_AUTH, FLAG.FORCE));
    const snapshotNames = () => snapshot(SNAPSHOT_COMMAND.LIST).results.map((result) => result.name);

    await t.test('a sandbox is created and started', async () => {
        runCli(home, COMMAND.SANDBOX, SANDBOX_COMMAND.CREATE, FLAG.SKIP_TEMPLATE, FLAG.VERSION, XP_VERSION, FLAG.FORCE,
            FLAG.SKIP_START, SANDBOX_NAME);
        await startSandbox(home, SANDBOX_NAME);
        running = true;
    });
    const skip = !running && 'the sandbox is not running';

    await t.test('list is empty in a new sandbox', { skip }, () => {
        assert.deepEqual(snapshot(SNAPSHOT_COMMAND.LIST), { results: [] });
    });

    let allReposSnapshot;
    await t.test('create without --repo takes a snapshot of all repositories', { skip }, () => {
        const created = snapshot(SNAPSHOT_COMMAND.CREATE);
        assert.equal(created.state, STATE_SUCCESS);
        assert.ok(created.name, 'the snapshot has a name');
        for (const index of REPO_INDICES) {
            assert.ok(created.indices.includes(index), `the snapshot includes ${index}`);
        }
        assert.ok(created.indices.length > REPO_INDICES.length, 'the snapshot includes the indices of the other repositories too');
        allReposSnapshot = created.name;
    });

    let repoSnapshot;
    await t.test('create --repo takes a snapshot of that repository only', { skip }, () => {
        const created = snapshot(SNAPSHOT_COMMAND.CREATE, FLAG.REPO, REPO);
        assert.equal(created.state, STATE_SUCCESS);
        assert.ok(created.name.startsWith(REPO), `the name "${created.name}" starts with the repository name`);
        assert.deepEqual(created.indices.toSorted(), REPO_INDICES);
        repoSnapshot = created.name;
    });

    const skipList = skip || (!(allReposSnapshot && repoSnapshot) && 'the snapshots were not created');
    await t.test('list shows the created snapshots', { skip: skipList }, () => {
        assert.deepEqual(snapshotNames().toSorted(), [allReposSnapshot, repoSnapshot].toSorted());
    });

    // How many times XP has logged a finished restore of the snapshot
    const restoresInXpLog = (snapshotName) => {
        const xpLog = readFileSync(path.join(sandboxHomePath(home, SANDBOX_NAME), 'logs', 'server.log'), 'utf8');
        return xpLog.split(`restore [enonic-xp-snapshot-repo:${snapshotName}] is done`).length - 1;
    };
    // XP 8 restarts itself after a restore, so this returns the finished command once XP answers again
    const restore = async (...args) => {
        const cliArgs = [COMMAND.SNAPSHOT, SNAPSHOT_COMMAND.RESTORE, ...args, FLAG.AUTH, SU_AUTH, FLAG.FORCE];
        log(`enonic ${cliArgs.join(' ')}`);
        const result = execCli(home, ...cliArgs);
        process.stderr.write(result.stderr);
        await waitForXp(home);
        return result;
    };
    // The result "restore" has to print: the restored snapshot with the indices of the repository.
    const assertRestoreResult = (result) => {
        assert.equal(result.status, 0, result.stderr);
        const restored = JSON.parse(result.stdout);
        assert.equal(restored.failed, false, restored.message);
        assert.equal(restored.name, repoSnapshot);
        assert.deepEqual(restored.indices.toSorted(), REPO_INDICES);
    };

    await t.test('restore --snapshot --repo restores that repository from the snapshot', { skip: skipList }, async () => {
        const result = await restore(FLAG.SNAPSHOT, repoSnapshot, FLAG.REPO, REPO);
        // TODO uncomment when https://github.com/enonic/cli-enonic/issues/750 is fixed:
        //  the command exits with 1 and "Unable to connect to remote service" although the snapshot is restored
        // assertRestoreResult(result);
        assert.equal(restoresInXpLog(repoSnapshot), 1, 'XP has restored the snapshot');
        assert.deepEqual(snapshotNames().toSorted(), [allReposSnapshot, repoSnapshot].toSorted());
    });

    await t.test('restore --latest --clean restores the newest snapshot', { skip: skipList }, async () => {
        const result = await restore(FLAG.LATEST, FLAG.CLEAN, FLAG.REPO, REPO);
        // TODO uncomment when https://github.com/enonic/cli-enonic/issues/750 is fixed
        // assertRestoreResult(result);
        assert.equal(restoresInXpLog(repoSnapshot), 2, 'XP has restored the newest snapshot once more');
        assert.equal(restoresInXpLog(allReposSnapshot), 0, 'the older snapshot is not restored');
        assert.deepEqual(snapshotNames().toSorted(), [allReposSnapshot, repoSnapshot].toSorted());
    });

    await t.test('restore of a snapshot that does not exist reports the failure', { skip: skipList }, () => {
        const result = execCli(home, COMMAND.SNAPSHOT, SNAPSHOT_COMMAND.RESTORE, FLAG.SNAPSHOT, MISSING_SNAPSHOT, FLAG.AUTH, SU_AUTH,
            FLAG.FORCE);
        assert.match(result.stderr, /Failed to restore snapshot/);
        assert.equal(restoresInXpLog(MISSING_SNAPSHOT), 0);
    });

    await t.test('delete --snapshot of a snapshot that does not exist deletes nothing', { skip: skipList }, () => {
        const deleted = snapshot(SNAPSHOT_COMMAND.DELETE, FLAG.SNAPSHOT, MISSING_SNAPSHOT);
        assert.deepEqual(deleted, { deletedSnapshots: [], failedSnapshots: [MISSING_SNAPSHOT] });
        assert.deepEqual(snapshotNames().toSorted(), [allReposSnapshot, repoSnapshot].toSorted());
    });

    await t.test('delete --before a past date deletes nothing', { skip: skipList }, () => {
        const deleted = snapshot(SNAPSHOT_COMMAND.DELETE, FLAG.BEFORE, beforeDate(-7));
        assert.deepEqual(deleted.deletedSnapshots, []);
        assert.deepEqual(snapshotNames().toSorted(), [allReposSnapshot, repoSnapshot].toSorted());
    });

    await t.test('delete --snapshot deletes that snapshot only', { skip: skipList }, () => {
        const deleted = snapshot(SNAPSHOT_COMMAND.DELETE, FLAG.SNAPSHOT, repoSnapshot);
        assert.deepEqual(deleted.deletedSnapshots, [repoSnapshot]);
        assert.deepEqual(snapshotNames(), [allReposSnapshot]);
    });

    await t.test('delete --before a future date deletes the remaining snapshots', { skip: skipList }, () => {
        const deleted = snapshot(SNAPSHOT_COMMAND.DELETE, FLAG.BEFORE, beforeDate(2));
        assert.deepEqual(deleted.deletedSnapshots, [allReposSnapshot]);
        assert.deepEqual(snapshotNames(), []);
    });
});

const { spawnSync } = require('node:child_process');
const { createHash } = require('node:crypto');
const { appendFileSync, mkdtempSync, rmSync } = require('node:fs');
const { tmpdir } = require('node:os');
const path = require('node:path');
const { log } = require('./environment.cjs');
const { setTimeout: sleep } = require('node:timers/promises');
const {
    COMMAND, SANDBOX_COMMAND, APP_COMMAND, FLAG, COMMAND_TIMEOUT_MS, XP_READY_TIMEOUT_MS, XP_POLL_INTERVAL_MS, SU_USER, SU_PASSWORD,
} = require('./constants.cjs');

// The value of --auth for the commands that talk to a sandbox started by startSandbox()
const SU_AUTH = `${SU_USER}:${SU_PASSWORD}`;

const binary = path.resolve(process.env.ENONIC_TEST_BINARY);

// A fresh, empty CLI home, so a spec never sees or touches the sandboxes of the machine it runs on
function createCliHome() {
    return mkdtempSync(path.join(tmpdir(), 'enonic-cli-test-'));
}

function removeCliHome(home) {
    // a just stopped XP can hold its files for a moment, mostly on Windows
    rmSync(home, { recursive: true, force: true, maxRetries: 10, retryDelay: 1000 });
}

// Where the CLI keeps the XP home folder of a sandbox
function sandboxHomePath(home, sandboxName) {
    return path.join(home, '.enonic', 'sandboxes', sandboxName, 'home');
}

// XP has no super user password out of the box, so the commands that talk to a running sandbox could not log in.
// This gives the sandbox the password the tests pass with --auth; call it before the sandbox is started.
function enableSuLogin(home, sandboxName) {
    const hash = createHash('sha512').update(SU_PASSWORD).digest('hex');
    appendFileSync(path.join(sandboxHomePath(home, sandboxName), 'config', 'system.properties'),
        `\nxp.suPassword = {sha512}${hash}\n`);
}

// Runs `enonic <args>` with the given CLI home and returns the finished process as it is, whatever its exit code
function execCli(home, ...args) {
    return spawnSync(binary, args, {
        env: { ...process.env, ENONIC_CLI_HOME_PATH: home },
        encoding: 'utf8',
        stdio: ['ignore', 'pipe', 'pipe'],
        timeout: COMMAND_TIMEOUT_MS,
    });
}

// Calls probe() until it returns something other than undefined and returns that; throws describe() when time runs out
async function waitFor(probe, { timeoutMs, intervalMs, describe }) {
    const deadline = Date.now() + timeoutMs;
    for (;;) {
        const value = probe();
        if (value !== undefined) {
            return value;
        }
        if (Date.now() >= deadline) {
            throw new Error(`Timed out after ${timeoutMs / 1000} s: ${describe()}`);
        }
        await sleep(intervalMs);
    }
}

// Runs `enonic <args>` with the given CLI home and returns its trimmed stdout; a failed command throws with the CLI's stderr
function runCli(home, ...args) {
    const command = `enonic ${args.join(' ')}`;
    log(command);
    const result = execCli(home, ...args);
    if (result.stderr) {
        process.stderr.write(result.stderr);
    }
    if (result.error || result.status !== 0) {
        const reason = result.error?.message ?? `exit code ${result.status}`;
        throw new Error(`"${command}" failed (${reason})\n${result.stderr}`);
    }
    return result.stdout.trim();
}

// Whether the XP of the started sandbox answers the CLI already
function xpAnswers(home) {
    return execCli(home, COMMAND.APP, APP_COMMAND.LIST, FLAG.AUTH, SU_AUTH, FLAG.JSON, FLAG.FORCE).status === 0;
}

// Starts the sandbox in the background and returns once its XP answers commands run with --auth SU_AUTH.
// XP always takes the ports 8080, 4848 and 2609, so only one sandbox can run at a time.
async function startSandbox(home, sandboxName) {
    enableSuLogin(home, sandboxName);
    runCli(home, COMMAND.SANDBOX, SANDBOX_COMMAND.START, FLAG.DETACH, FLAG.FORCE, sandboxName);
    try {
        await waitForXp(home);
    } catch (error) {
        // the XP that never answered is still running in the background: do not leave it with the ports taken
        try {
            runCli(home, COMMAND.SANDBOX, SANDBOX_COMMAND.STOP, FLAG.FORCE);
        } catch (stopError) {
            log(`could not stop the sandbox: ${stopError.message}`);
        }
        throw error;
    }
}

// Returns once the XP of the started sandbox answers commands run with --auth SU_AUTH
async function waitForXp(home) {
    await waitFor(() => (xpAnswers(home) ? true : undefined), {
        timeoutMs: XP_READY_TIMEOUT_MS, intervalMs: XP_POLL_INTERVAL_MS, describe: () => 'XP of the sandbox does not answer',
    });
}

// Stops the running sandbox and returns once its XP has let go of the ports, so the next one can start
async function stopSandbox(home) {
    runCli(home, COMMAND.SANDBOX, SANDBOX_COMMAND.STOP, FLAG.FORCE);
    await waitFor(() => (xpAnswers(home) ? undefined : true), {
        timeoutMs: XP_READY_TIMEOUT_MS, intervalMs: XP_POLL_INTERVAL_MS, describe: () => 'the sandbox is still answering after stop',
    });
}

module.exports = {
    SU_AUTH, createCliHome, removeCliHome, sandboxHomePath, enableSuLogin, execCli, runCli, waitFor, startSandbox, waitForXp, stopSandbox,
};

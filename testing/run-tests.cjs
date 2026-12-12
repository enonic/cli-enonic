// Runs every *.test.cjs spec in this folder: live results go to the console,
// an HTML report goes to build/reports/index.html.
const { spawnSync } = require('node:child_process');
const { mkdirSync, existsSync } = require('node:fs');
const path = require('node:path');
const { log, logEnvironment } = require('./libs/environment.cjs');

const reportFile = path.join(__dirname, 'build', 'reports', 'index.html');

logEnvironment();

const binary = process.env.ENONIC_TEST_BINARY;
if (!binary || !existsSync(binary)) {
    log(`ERROR: ENONIC_TEST_BINARY must point to the enonic binary under test, got: ${binary}`);
    process.exit(1);
}
// the specs run with this folder as cwd, so a relative path would no longer resolve there
process.env.ENONIC_TEST_BINARY = path.resolve(binary);

mkdirSync(path.dirname(reportFile), { recursive: true });

log('Starting the CLI tests');
const result = spawnSync(process.execPath, [
    '--test',
    '--test-reporter=spec', '--test-reporter-destination=stdout',
    '--test-reporter=./libs/html-reporter.cjs', `--test-reporter-destination=${reportFile}`,
    ...process.argv.slice(2),
], { cwd: __dirname, stdio: 'inherit' });

log(`CLI tests finished with exit code ${result.status}`);
log(`HTML report: ${reportFile}`);
process.exit(result.status ?? 1);

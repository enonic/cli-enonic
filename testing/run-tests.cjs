// Runs the *.test.cjs specs here (or the ones given as arguments) and writes
// build/reports/junit.xml and build/reports/index.html
const { spawnSync } = require('node:child_process');
const { mkdirSync, existsSync, readdirSync } = require('node:fs');
const path = require('node:path');
const { log, logEnvironment } = require('./libs/environment.cjs');

const reportFile = path.join(__dirname, 'build', 'reports', 'junit.xml');
const htmlReportFile = path.join(__dirname, 'build', 'reports', 'index.html');

function fail(message) {
    log(`ERROR: ${message}`);
    process.exit(1);
}

logEnvironment();

const binary = process.env.ENONIC_TEST_BINARY;
if (!binary || !existsSync(binary)) {
    fail(`ENONIC_TEST_BINARY must point to the enonic binary under test, got: ${binary}`);
}
// the specs run with this folder as cwd, so a relative path would no longer resolve there
process.env.ENONIC_TEST_BINARY = path.resolve(binary);

const specs = process.argv.length > 2
    ? process.argv.slice(2)
    : readdirSync(__dirname, { recursive: true })
        .filter((file) => file.endsWith('.test.cjs') && !file.startsWith(`build${path.sep}`))
        .sort();
if (specs.length === 0) {
    fail(`no *.test.cjs specs found in ${__dirname}`);
}

mkdirSync(path.dirname(reportFile), { recursive: true });

log(`Starting the CLI tests: ${specs.join(', ')}`);
const result = spawnSync(process.execPath, [
    '--test',
    // one spec at a time: a started XP always takes the same ports, so two specs cannot run a sandbox at once
    '--test-concurrency=1',
    '--test-reporter=spec', '--test-reporter-destination=stdout',
    '--test-reporter=junit', `--test-reporter-destination=${reportFile}`,
    '--test-reporter=./libs/html-reporter.cjs', `--test-reporter-destination=${htmlReportFile}`,
    ...specs,
], { cwd: __dirname, stdio: 'inherit' });

if (result.error || result.signal) {
    fail(`the test run did not finish: ${result.error?.message ?? `killed by ${result.signal}`}`);
}
log(`CLI tests finished with exit code ${result.status}`);
log(`JUnit report: ${reportFile}`);
log(`HTML report: ${htmlReportFile}`);
process.exit(result.status);

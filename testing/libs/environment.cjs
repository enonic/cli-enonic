const os = require('node:os');

const onGithubActions = process.env.GITHUB_ACTIONS === 'true';

function describeEnvironment() {
    const info = {
        'Environment': onGithubActions ? 'GitHub Actions' : 'local machine',
        'OS': `${os.type()} ${os.release()} (${process.platform}/${process.arch})`,
        'Node.js': process.version,
        'CLI binary': process.env.ENONIC_TEST_BINARY || '(ENONIC_TEST_BINARY is not set)',
    };
    if (onGithubActions) {
        const { GITHUB_SERVER_URL, GITHUB_REPOSITORY, GITHUB_RUN_ID } = process.env;
        Object.assign(info, {
            'Workflow': `${process.env.GITHUB_WORKFLOW} / ${process.env.GITHUB_JOB}`,
            'Run': `${GITHUB_SERVER_URL}/${GITHUB_REPOSITORY}/actions/runs/${GITHUB_RUN_ID}`,
            'Run number': `${process.env.GITHUB_RUN_NUMBER} (attempt ${process.env.GITHUB_RUN_ATTEMPT})`,
            'Branch': process.env.GITHUB_REF_NAME,
            'Commit': process.env.GITHUB_SHA,
            'Triggered by': `${process.env.GITHUB_ACTOR} (${process.env.GITHUB_EVENT_NAME})`,
            'Runner': `${process.env.RUNNER_NAME} (${process.env.RUNNER_OS}/${process.env.RUNNER_ARCH})`,
        });
    }
    return info;
}

function log(message) {
    const prefix = onGithubActions ? '[GitHub Actions]' : '[local]';
    console.log(`${new Date().toISOString()} ${prefix} ${message}`);
}

function logEnvironment() {
    log(onGithubActions ? 'Tests are running on GitHub Actions' : 'Tests are running on a local machine');
    for (const [key, value] of Object.entries(describeEnvironment())) {
        log(`  ${key}: ${value}`);
    }
}

module.exports = { onGithubActions, describeEnvironment, log, logEnvironment };

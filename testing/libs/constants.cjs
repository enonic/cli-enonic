const { property } = require('./properties.cjs');

module.exports = Object.freeze({
    COMMAND: Object.freeze({
        SANDBOX: 'sandbox',
        APP: 'app',
        SNAPSHOT: 'snapshot',
        DUMP: 'dump',
        AUDITLOG: 'auditlog',
    }),
    SANDBOX_COMMAND: Object.freeze({
        LIST: 'list',
        CREATE: 'create',
        DELETE: 'delete',
        START: 'start',
        STOP: 'stop',
    }),
    APP_COMMAND: Object.freeze({
        LIST: 'list',
    }),
    SNAPSHOT_COMMAND: Object.freeze({
        LIST: 'list',
        CREATE: 'create',
        RESTORE: 'restore',
        DELETE: 'delete',
    }),
    DUMP_COMMAND: Object.freeze({
        LIST: 'list',
        LS: 'ls',
        CREATE: 'create',
        LOAD: 'load',
        DELETE: 'delete',
    }),
    AUDITLOG_COMMAND: Object.freeze({
        CLEANUP: 'cleanup',
    }),
    FLAG: Object.freeze({
        ALL: '--all',
        VERSION: '--version',
        TEMPLATE: '--template',
        FORCE: '--force',
        SKIP_TEMPLATE: '--skip-template',
        SKIP_START: '--skip-start',
        DETACH: '--detach',
        AUTH: '--auth',
        JSON: '--json',
        REPO: '--repo',
        SNAPSHOT: '--snapshot',
        LATEST: '--latest',
        CLEAN: '--clean',
        BEFORE: '--before',
        DUMP: '-d',
        SKIP_VERSIONS: '--skip-versions',
        AGE: '--age',
    }),
    XP_VERSION: property('xp.version'),
    COMMAND_TIMEOUT_MS: 300000,
    // how long a started XP gets to come up and install the applications of a template
    XP_READY_TIMEOUT_MS: 300000,
    XP_POLL_INTERVAL_MS: 5000,
    // after XP logs a failed installation, how long the other applications of the template get to finish
    XP_INSTALL_ERROR_GRACE_MS: 15000,
    // the super user the tests give to a sandbox, see enableSuLogin() in cli.cjs
    SU_USER: 'su',
    SU_PASSWORD: 'password',
});

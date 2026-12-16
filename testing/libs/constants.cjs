const { property } = require('./properties.cjs');

module.exports = Object.freeze({
    COMMAND: Object.freeze({
        SANDBOX: 'sandbox',
    }),
    SANDBOX_COMMAND: Object.freeze({
        LIST: 'list',
        CREATE: 'create',
        DELETE: 'delete',
    }),
    FLAG: Object.freeze({
        ALL: '--all',
        VERSION: '--version',
        FORCE: '--force',
        SKIP_TEMPLATE: '--skip-template',
        SKIP_START: '--skip-start',
    }),
    XP_VERSION: property('xp.version'),
    COMMAND_TIMEOUT_MS: 300000,
});

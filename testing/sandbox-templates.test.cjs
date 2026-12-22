const { test } = require('node:test');
const assert = require('node:assert/strict');
const { existsSync, readFileSync } = require('node:fs');
const path = require('node:path');
const { createCliHome, removeCliHome, sandboxHomePath, enableSuLogin, execCli, runCli, waitFor } = require('./libs/cli.cjs');
const { log } = require('./libs/environment.cjs');
const {
    COMMAND, SANDBOX_COMMAND, APP_COMMAND, FLAG, XP_VERSION, XP_READY_TIMEOUT_MS, XP_POLL_INTERVAL_MS, XP_INSTALL_ERROR_GRACE_MS,
    SU_USER, SU_PASSWORD,
} = require('./libs/constants.cjs');

// The file `sandbox create` writes into the sandbox; XP installs the applications listed there on its first start
const TEMPLATE_FILE = path.join('config', 'enonic-xp.template');
const SERVER_LOG_FILE = path.join('logs', 'server.log');
// What XP logs when the task that installs one application of the template fails
const INSTALL_ERROR = /^.*ERROR.*Error executing named task \[com\.enonic\.xp\.app\.sdk:install-app\].*$/m;

const APP = Object.freeze({
    CONTENT_STUDIO: 'com.enonic.app.contentstudio',
    DATA_TOOLBOX: 'systems.rcd.enonic.datatoolbox',
    GUILLOTINE: 'com.enonic.app.guillotine',
    INTRO: 'com.enonic.app.intro',
    SUPERHERO_BLOG: 'com.enonic.app.superhero',
    NEXT_XP: 'com.enonic.app.nextxp',
    HEADLESS_MOVIE_DB: 'com.enonic.app.hmdb',
    REACT4XP_DEMO: 'com.enonic.app.react4xpdemo',
    SEO_META_FIELDS: 'com.enonic.app.metafields',
    ROBOTS_TXT: 'com.enonic.app.robotstxt',
    SITEMAP_XML: 'com.enonic.app.sitemapxml',
    GOOGLE_ANALYTICS: 'com.enonic.app.ga',
    SITEIMPROVE: 'com.enonic.app.siteimprove',
    OFFICE_LEAGUE: 'com.enonic.app.officeleague',
});

// The solution templates of Enonic Market, by the name shown in the "Select template" prompt,
// with the applications each of them has to bring into the sandbox.
// `notInstallable` lists the applications of a template that XP 8 cannot install: Market has no version of them
// for XP 8, and the install-app task of com.enonic.xp.app.sdk fails with 'Cannot read property "data" from undefined'.
// The CLI still has to write them into the sandbox, but the started sandbox is not required to have them.
// Remove an application from `notInstallable` once the template or the application is fixed in Market.
const TEMPLATES = Object.freeze([
    { template: 'Introduction', sandbox: 'TplIntroduction',
        apps: [APP.CONTENT_STUDIO, APP.DATA_TOOLBOX, APP.GUILLOTINE, APP.INTRO] },
    { template: 'Blog Demo', sandbox: 'TplBlogDemo',
        apps: [APP.CONTENT_STUDIO, APP.DATA_TOOLBOX, APP.SUPERHERO_BLOG] },
    { template: 'Essentials', sandbox: 'TplEssentials',
        apps: [APP.CONTENT_STUDIO, APP.DATA_TOOLBOX, APP.GUILLOTINE] },
    { template: 'Headless Movie DB', sandbox: 'TplHeadlessMovieDb',
        apps: [APP.CONTENT_STUDIO, APP.DATA_TOOLBOX, APP.GUILLOTINE, APP.NEXT_XP, APP.HEADLESS_MOVIE_DB, APP.REACT4XP_DEMO] },
    { template: 'SiteKit', sandbox: 'TplSiteKit',
        apps: [APP.CONTENT_STUDIO, APP.SEO_META_FIELDS, APP.ROBOTS_TXT, APP.SITEMAP_XML, APP.GOOGLE_ANALYTICS, APP.SITEIMPROVE,
            APP.GUILLOTINE, APP.DATA_TOOLBOX],
        notInstallable: [APP.GOOGLE_ANALYTICS] },
    { template: 'PWA Demo', sandbox: 'TplPwaDemo',
        apps: [APP.DATA_TOOLBOX, APP.OFFICE_LEAGUE],
        notInstallable: [APP.OFFICE_LEAGUE] },
    { template: 'Clean/Empty', sandbox: 'TplCleanEmpty',
        apps: [] },
]);

test('sandbox create with a template from Enonic Market', async (t) => {
    const home = createCliHome();
    const sandbox = (...args) => runCli(home, COMMAND.SANDBOX, ...args);
    const appList = () => execCli(home, COMMAND.APP, APP_COMMAND.LIST, FLAG.AUTH, `${SU_USER}:${SU_PASSWORD}`, FLAG.JSON, FLAG.FORCE);

    // The keys of the applications the running sandbox reports, or undefined while XP does not answer yet
    function installedApps() {
        const result = appList();
        if (result.status !== 0) {
            return undefined;
        }
        return JSON.parse(result.stdout).applications.map((app) => app.key);
    }

    // The line XP logged for a failed installation of a template application, or undefined when there is none
    function installError(sandboxName) {
        const logFile = path.join(sandboxHomePath(home, sandboxName), SERVER_LOG_FILE);
        return existsSync(logFile) ? readFileSync(logFile, 'utf8').match(INSTALL_ERROR)?.[0] : undefined;
    }

    let running = false;
    async function stopSandbox() {
        if (!running) {
            return;
        }
        sandbox(SANDBOX_COMMAND.STOP, FLAG.FORCE);
        // the next sandbox needs the same ports, so wait until this one has really let go of them
        await waitFor(() => (appList().status !== 0 ? true : undefined), {
            timeoutMs: XP_READY_TIMEOUT_MS, intervalMs: XP_POLL_INTERVAL_MS, describe: () => 'the sandbox is still answering after stop',
        });
        running = false;
    }

    t.after(async () => {
        // never leave an XP behind, whatever happened in the tests
        await stopSandbox().catch((error) => log(`could not stop the sandbox: ${error.message}`));
        removeCliHome(home);
    });

    for (const { template, sandbox: sandboxName, apps, notInstallable = [] } of TEMPLATES) {
        const required = apps.filter((app) => !notInstallable.includes(app));
        await t.test(`template "${template}"`, async (t) => {
            let created = false;
            await t.test(`create registers the sandbox with ${apps.length || 'no'} applications to install`, () => {
                sandbox(SANDBOX_COMMAND.CREATE, FLAG.TEMPLATE, template, FLAG.VERSION, XP_VERSION, FLAG.FORCE, FLAG.SKIP_START,
                    sandboxName);
                created = true;

                assert.match(sandbox(SANDBOX_COMMAND.LIST), new RegExp(`^\\s*${sandboxName} \\(`, 'm'));

                const templateFile = path.join(sandboxHomePath(home, sandboxName), TEMPLATE_FILE);
                if (apps.length === 0) {
                    assert.equal(existsSync(templateFile), false,
                        `${templateFile} must not be written for a template without applications`);
                    return;
                }
                const written = JSON.parse(readFileSync(templateFile, 'utf8')).map((app) => app.key);
                assert.deepEqual(written.toSorted(), apps.toSorted());
            });

            const skip = (!created && 'the sandbox was not created') || (apps.length === 0 && 'the template has no applications');
            const startedName = notInstallable.length
                ? `the started sandbox has the applications installed, except ${notInstallable.join(', ')} (known issue)`
                : 'the started sandbox has all the applications installed';
            await t.test(startedName, { skip }, async (t) => {
                enableSuLogin(home, sandboxName);
                sandbox(SANDBOX_COMMAND.START, FLAG.DETACH, FLAG.FORCE, sandboxName);
                running = true;
                try {
                    let installed = [];
                    let errorSeenAt;
                    const missing = () => required.filter((app) => !installed.includes(app));
                    await waitFor(() => {
                        installed = installedApps() ?? installed;
                        if (missing().length === 0) {
                            return true;
                        }
                        // an application XP failed to install never shows up, so do not wait the whole timeout for it;
                        // the short grace period lets the other applications finish, so only the real ones are reported
                        const error = installError(sandboxName);
                        errorSeenAt ??= error && Date.now();
                        if (error && Date.now() - errorSeenAt >= XP_INSTALL_ERROR_GRACE_MS) {
                            throw new Error(`XP failed to install: ${missing().join(', ')}\n${error}`);
                        }
                        return undefined;
                    }, {
                        timeoutMs: XP_READY_TIMEOUT_MS,
                        intervalMs: XP_POLL_INTERVAL_MS,
                        describe: () => `not installed: ${missing().join(', ')}; installed: ${installed.join(', ') || 'nothing, XP did not answer'}`,
                    });
                    log(`"${template}": installed ${required.join(', ')}`);
                    for (const app of notInstallable) {
                        const note = installed.includes(app)
                            ? `${app} is installed now: the known issue looks fixed, remove it from notInstallable`
                            : `known issue: ${app} is not installed, XP 8 cannot install it from Market`;
                        log(`"${template}": ${note}`);
                        t.diagnostic(note);
                    }
                } finally {
                    await stopSandbox();
                }
            });
        });
    }
});

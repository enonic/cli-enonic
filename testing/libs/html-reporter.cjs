// node:test custom reporter that renders the whole run as a single self-contained HTML page.
// Usage: node --test --test-reporter=./libs/html-reporter.cjs --test-reporter-destination=build/reports/index.html
const path = require('node:path');
const { inspect } = require('node:util');
const { describeEnvironment } = require('./environment.cjs');

const escapeHtml = (value) => String(value)
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;');

const formatDuration = (ms) => (ms >= 1000 ? `${(ms / 1000).toFixed(1)} s` : `${Math.round(ms)} ms`);

function statusOf(event, data) {
    if (data.skip !== undefined) return 'skipped';
    if (data.todo !== undefined) return 'todo';
    return event === 'test:pass' ? 'passed' : 'failed';
}

function renderTest(test) {
    const error = test.error
        ? `<pre class="error">${escapeHtml(test.error)}</pre>`
        : '';
    const children = test.children.length
        ? `<ul>${test.children.map(renderTest).join('')}</ul>`
        : '';
    return `<li class="${test.status}">
<div class="row"><span class="badge">${test.status}</span><span class="name">${escapeHtml(test.name)}</span><span class="duration">${formatDuration(test.duration)}</span></div>
${error}${children}</li>`;
}

function renderPage({ files, counts, duration, output, startedAt }) {
    // a run where nothing passed proves nothing, so it must not read as a success
    const failed = counts.failed > 0 || counts.passed === 0;
    const envRows = Object.entries(describeEnvironment())
        .map(([key, value]) => {
            const text = escapeHtml(value);
            const cell = /^https?:\/\//.test(value) ? `<a href="${text}">${text}</a>` : text;
            return `<tr><th>${escapeHtml(key)}</th><td>${cell}</td></tr>`;
        })
        .join('');
    const fileSections = [...files.entries()]
        .map(([file, tests]) => `<h2>${escapeHtml(file)}</h2><ul class="tree">${tests.map(renderTest).join('')}</ul>`)
        .join('');
    const log = output.length
        ? `<h2>Output</h2><pre class="log">${escapeHtml(output.join(''))}</pre>`
        : '';

    return `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<title>Enonic CLI test report</title>
<style>
  body { font: 14px/1.5 -apple-system, "Segoe UI", Roboto, sans-serif; margin: 2rem auto; max-width: 1000px; padding: 0 1rem; color: #24292f; }
  h1 { margin-bottom: .25rem; }
  h2 { margin-top: 2rem; font-size: 1.1rem; border-bottom: 1px solid #d0d7de; padding-bottom: .25rem; }
  .verdict { display: inline-block; padding: .2rem .8rem; border-radius: 1rem; color: #fff; font-weight: 600; }
  .verdict.ok { background: #1a7f37; } .verdict.ko { background: #cf222e; }
  .counts span { margin-right: 1.25rem; }
  table { border-collapse: collapse; margin-top: 1rem; }
  th { text-align: left; padding: .15rem 1rem .15rem 0; color: #57606a; font-weight: 500; vertical-align: top; }
  td { padding: .15rem 0; word-break: break-all; }
  ul { list-style: none; padding-left: 1.5rem; margin: 0; } ul.tree { padding-left: 0; }
  .row { display: flex; gap: .75rem; align-items: baseline; padding: .2rem 0; }
  .name { flex: 1; } .duration { color: #57606a; white-space: nowrap; }
  .badge { font-size: .75rem; text-transform: uppercase; font-weight: 600; min-width: 4.5rem; }
  .passed > .row .badge { color: #1a7f37; } .failed > .row .badge { color: #cf222e; }
  .skipped > .row .badge, .todo > .row .badge { color: #9a6700; }
  pre { background: #f6f8fa; padding: .75rem; border-radius: 6px; overflow-x: auto; white-space: pre-wrap; }
  pre.error { border-left: 3px solid #cf222e; margin: .25rem 0 .5rem 5.25rem; }
</style>
</head>
<body>
<h1>Enonic CLI test report</h1>
<p><span class="verdict ${failed ? 'ko' : 'ok'}">${failed ? 'FAILED' : 'PASSED'}</span>${counts.failed === 0 && failed ? ' No test passed.' : ''}</p>
<p class="counts">
  <span>Passed: <b>${counts.passed}</b></span>
  <span>Failed: <b>${counts.failed}</b></span>
  <span>Skipped: <b>${counts.skipped + counts.todo}</b></span>
  <span>Duration: <b>${formatDuration(duration)}</b></span>
  <span>Started: <b>${escapeHtml(startedAt.toISOString())}</b></span>
</p>
<table>${envRows}</table>
${fileSections}
${log}
</body>
</html>
`;
}

module.exports = async function* htmlReporter(source) {
    const startedAt = new Date();
    const files = new Map();    // spec file -> top-level tests
    const pending = new Map();  // spec file -> finished tests still waiting for their parent
    const counts = { passed: 0, failed: 0, skipped: 0, todo: 0 };
    const output = [];

    for await (const { type, data } of source) {
        if (type === 'test:stdout' || type === 'test:stderr') {
            output.push(data.message);
            continue;
        }
        if (type !== 'test:pass' && type !== 'test:fail') {
            continue;
        }
        const file = data.file ? path.relative(process.cwd(), data.file) : '(unknown file)';
        // with process isolation node may report a spec file as a test of its own; a failed one
        // (the spec crashed while loading) has to stay visible
        if (type === 'test:pass' && data.nesting === 0 && data.file && data.name === data.file) {
            continue;
        }
        const stack = pending.get(file) || [];
        pending.set(file, stack);

        // a parent is reported after its subtests, so everything deeper on the stack belongs to it
        const children = [];
        while (stack.length && stack[stack.length - 1].nesting > data.nesting) {
            children.unshift(stack.pop());
        }
        const status = statusOf(type, data);
        const isLeaf = children.length === 0;
        const cause = data.details?.error?.cause ?? data.details?.error;
        // a parent that fails only because a subtest did adds nothing: the subtest carries the real error.
        // A parent failing on its own (a hook or cleanup threw) is a failure in its own right.
        const aggregatesSubtests = !isLeaf && status === 'failed' &&
            data.details?.error?.failureType === 'subtestsFailed';
        const ownFailure = status === 'failed' && !aggregatesSubtests;
        if (isLeaf || ownFailure) {
            counts[status]++;
        }
        const test = {
            name: data.name,
            nesting: data.nesting,
            status,
            duration: data.details?.duration_ms ?? 0,
            error: ownFailure && cause ? inspect(cause, { colors: false, depth: 4 }) : '',
            children,
        };
        if (data.nesting === 0) {
            if (!files.has(file)) files.set(file, []);
            files.get(file).push(test);
        } else {
            stack.push(test);
        }
    }

    yield renderPage({ files, counts, duration: Date.now() - startedAt.getTime(), output, startedAt });
};

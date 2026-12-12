const { readFileSync } = require('node:fs');
const path = require('node:path');

const file = path.join(__dirname, '..', 'test.properties');

const properties = Object.fromEntries(
    readFileSync(file, 'utf8')
        .split(/\r?\n/)
        .map((line) => line.trim())
        .filter((line) => line && !line.startsWith('#'))
        .map((line) => {
            const separator = line.indexOf('=');
            return [line.slice(0, separator).trim(), line.slice(separator + 1).trim()];
        }),
);

function property(name) {
    const value = properties[name];
    if (!value) {
        throw new Error(`Property "${name}" is not set in ${file}`);
    }
    return value;
}

module.exports = { property };

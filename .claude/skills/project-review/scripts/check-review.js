// Checks review files and prints the status a browser would show.
// Usage: node check-review.js review/code-review-<date>.html [...]
const fs = require('fs')

const RENDER = '// ---------- Rendering'
const STATUSES = ['offen', 'in Arbeit', 'erledigt', 'verworfen']
const SEVERITIES = ['Hoch', 'Mittel', 'Niedrig']
let failed = false

function duplicates(list) {
  return [...new Set(list.filter((x, i) => list.indexOf(x) !== i))]
}

for (const file of process.argv.slice(2)) {
  const errors = []
  try {
    const script = fs.readFileSync(file, 'utf8').split('<script>')[1]?.split('</script>')[0]
    if (!script?.includes(RENDER)) throw new Error('not a review file (data script not found)')
    new Function(script) // syntax of the whole script, rendering included

    const store = {}
    const localStorage = { getItem: (k) => store[k] ?? null, setItem: (k, v) => { store[k] = v } }
    const { state, FINDINGS, TESTS, QUESTIONS, PRESETS, statusOf } = new Function(
      'localStorage',
      script.split(RENDER)[0] + ';return { state, FINDINGS, TESTS, QUESTIONS, PRESETS, statusOf }',
    )(localStorage)

    const ids = FINDINGS.map((f) => f.id)
    const checks = [...TESTS, ...QUESTIONS].map(([id]) => id)
    for (const d of duplicates(ids)) errors.push(`duplicate finding ${d}`)
    for (const d of duplicates(checks)) errors.push(`duplicate check ${d}`)
    for (const d of duplicates(PRESETS.map((p) => p.key))) errors.push(`duplicate preset key ${d}`)
    for (const f of FINDINGS) {
      if (!SEVERITIES.includes(f.sev)) errors.push(`${f.id}: severity "${f.sev}"`)
      if (typeof f.prio !== 'number') errors.push(`${f.id}: prio is not a number`)
      for (const k of ['cat', 'title', 'problem', 'fix']) if (!f[k]) errors.push(`${f.id}: ${k} missing`)
      if (!f.locs?.length) errors.push(`${f.id}: no locations`)
      for (const l of f.locs ?? []) if (!/^[^:]+:\d+$/.test(l)) errors.push(`${f.id}: location "${l}" is not path:line`)
    }
    for (const p of PRESETS) {
      for (const id of p.ids ?? []) if (!ids.includes(id)) errors.push(`preset ${p.key}: unknown finding ${id}`)
      for (const id of p.checks ?? []) if (!checks.includes(id)) errors.push(`preset ${p.key}: unknown check ${id}`)
      if (p.status && !STATUSES.includes(p.status)) errors.push(`preset ${p.key}: status "${p.status}"`)
      if (p.ids?.length && !p.note) errors.push(`preset ${p.key}: note missing`)
    }

    console.log(`${file}: ${ids.length} findings`)
    for (const s of STATUSES) {
      const hit = ids.filter((id) => statusOf(id) === s)
      if (hit.length) console.log(`  ${s} (${hit.length}): ${hit.join(' ')}`)
    }
    console.log(`  unchecked tests/questions: ${checks.filter((id) => !state.checks[id]).join(' ') || '-'}`)
  } catch (err) {
    errors.push(err.message)
  }
  for (const e of errors) console.error(`  ERROR ${file}: ${e}`)
  if (errors.length) failed = true
}
if (process.argv.length < 3) { console.error('usage: node check-review.js <review.html> ...'); failed = true }
process.exit(failed ? 1 : 0)

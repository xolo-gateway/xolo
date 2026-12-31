import assert from 'node:assert/strict'
import { test } from 'node:test'
import { dateRangeProblem, rangesSummary, type DateRange } from './dateRange.ts'

test('the periods the engine accepts have no problem', () => {
  for (const ranges of [
    [{ start: '2027-01-01', end: '2027-01-31' }],
    [{ end: '2027-01-31' }],
    [{ start: '2027-01-31', end: '' }],
    [{ start: '2026-12-24', end: '2027-01-02', yearly: true }],
    [{ start: '2028-02-29', end: '2028-02-29' }],
  ]) {
    assert.equal(dateRangeProblem({ ranges, timezone: 'Europe/Paris' }), null)
  }
})

test('what the engine refuses is named', () => {
  const problem = (...ranges: DateRange[]) => dateRangeProblem({ ranges })
  assert.equal(dateRangeProblem({}), 'empty')
  assert.equal(problem({ start: '2027-01-01' }, {}), 'unbounded')
  assert.equal(problem(null as unknown as DateRange), 'unbounded')
  assert.equal(dateRangeProblem({ ranges: {} as unknown as DateRange[] }), 'empty')
  assert.equal(problem({ start: '2027-02-30' }), 'invalid')
  assert.equal(problem({ start: '2027-02-02', end: '2027-02-01' }), 'reversed')
  assert.equal(problem({ start: '2027-02-02', yearly: true }), 'yearlyBounds')
  assert.equal(problem({ start: '2027-02-02', end: '2028-02-02', yearly: true }), 'yearlyLength')
  assert.equal(dateRangeProblem({ ranges: [{ start: '2027-01-01' }], timezone: 'Mars/Olympus' }), 'timezone')
})

test('the summary reads in the language of the page', () => {
  assert.equal(rangesSummary([{ start: '2027-01-15', end: '2027-01-31' }], 'fr'), '15/01/2027 → 31/01/2027')
  assert.equal(rangesSummary([{ end: '2027-01-31' }, { start: '2027-05-01' }], 'fr'), '… → 31/01/2027 +1')
  assert.equal(rangesSummary([{ start: '2027-05-01', end: '2027-05-01', yearly: true }], 'fr'), '01/05 ↻')
  assert.equal(rangesSummary([{}, null as unknown as DateRange], 'fr'), '')
})

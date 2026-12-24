import assert from 'node:assert/strict'
import { test } from 'node:test'
import { history, type Turn } from './history.ts'

let id = 0
const user = (content: string): Turn => ({ id: id++, role: 'user', content })
const reply = (content: string, rest: Partial<Turn> = {}): Turn => ({ id: id++, role: 'assistant', content, ...rest })

test('history gives the model the questions that got a reply, with it', () => {
  assert.deepEqual(history([]), [])
  assert.deepEqual(history([user('a'), reply('A'), user('b'), reply('B')]), [
    { role: 'user', content: 'a' },
    { role: 'assistant', content: 'A' },
    { role: 'user', content: 'b' },
    { role: 'assistant', content: 'B' },
  ])
})

test('history leaves out a question without a reply, and keeps a partial one', () => {
  assert.deepEqual(history([user('a'), reply('', { error: 'refused' }), user('b'), reply('B…', { stopped: true })]), [
    { role: 'user', content: 'b' },
    { role: 'assistant', content: 'B…' },
  ])
})

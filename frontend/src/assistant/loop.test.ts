import assert from 'node:assert/strict'
import { test } from 'node:test'
import type { ChatMessage, Completion, ToolCall } from '../chat/completion.ts'
import { forget, runAgent, settle, type AgentRun, type AgentTool } from './loop.ts'

const call = (id: string, name: string, args: string): ToolCall => ({ id, type: 'function', function: { name, arguments: args } })
const reply = (rest: Partial<Completion>): Completion => ({
  content: '',
  toolCalls: [],
  finishReason: rest.toolCalls ? 'tool_calls' : 'stop',
  usage: { prompt_tokens: 10, completion_tokens: 2, prompt_tokens_details: { cached_tokens: 4 } },
  ...rest,
})

const echo: AgentTool = {
  name: 'echo',
  description: '',
  parameters: {},
  run: async args => ({ output: `echo ${args.text}`, final: args.final === true }),
}

function start(replies: Completion[], rest: Partial<AgentRun> = {}) {
  const transcript: ChatMessage[] = [{ role: 'user', content: 'go' }]
  const usage: number[] = []
  let asked = 0
  const run: AgentRun = {
    transcript,
    tools: [echo],
    complete: async () => replies[asked++] ?? reply({ toolCalls: [call('x', 'echo', '{}')] }),
    signal: new AbortController().signal,
    maxTurns: 5,
    onText: () => undefined,
    onReasoning: () => undefined,
    onTurn: () => undefined,
    onUsage: total => usage.push(total.prompt_tokens, total.prompt_tokens_details?.cached_tokens ?? 0),
    ...rest,
  }
  return { transcript, usage, asked: () => asked, outcome: runAgent(run) }
}

test('the agent runs the tools called, until the model answers', async () => {
  const calls = [call('1', 'echo', '{"text":"a"}'), call('2', 'nope', '{}'), call('3', 'echo', '{"text":'), call('4', 'echo', '[]')]
  const agent = start([reply({ content: 'let me see', toolCalls: calls }), reply({ content: 'done' })])
  assert.equal(await agent.outcome, 'done')
  assert.deepEqual(agent.transcript.slice(1, 4), [
    { role: 'assistant', content: 'let me see', tool_calls: calls },
    { role: 'tool', tool_call_id: '1', content: 'echo a' },
    { role: 'tool', tool_call_id: '2', content: 'error: there is no tool named "nope"' },
  ])
  assert.match((agent.transcript[4] as { content: string }).content, /not valid JSON/)
  assert.match((agent.transcript[5] as { content: string }).content, /must be a JSON object/)
  assert.deepEqual(agent.transcript[6], { role: 'assistant', content: 'done' })
  assert.deepEqual(agent.usage, [10, 4, 20, 8])
})

test('a final tool ends the work, and so does the limit of requests', async () => {
  const final = start([reply({ toolCalls: [call('1', 'echo', '{"final":true}')] })])
  assert.equal(await final.outcome, 'done')
  assert.equal(final.asked(), 1)

  const endless = start([])
  assert.equal(await endless.outcome, 'limit')
  assert.equal(endless.asked(), 5)
})

test('calls cut short do not run', async () => {
  for (const finishReason of ['length', null]) {
    const agent = start([reply({ content: 'I will', toolCalls: [call('1', 'echo', '{"text":"a"}')], finishReason })])
    assert.equal(await agent.outcome, 'truncated')
    assert.deepEqual(agent.transcript.slice(1), [{ role: 'assistant', content: 'I will' }])
  }
})

test('an interrupted step stays out of the transcript', async () => {
  const controller = new AbortController()
  const slow: AgentTool = { ...echo, run: async () => (controller.abort(), { output: 'late' }) }
  const agent = start([reply({ toolCalls: [call('1', 'echo', '{}')] })], { tools: [slow], signal: controller.signal })
  await assert.rejects(agent.outcome)
  assert.deepEqual(agent.transcript, [{ role: 'user', content: 'go' }])
})

test('settle leaves a transcript that takes another message', () => {
  const unanswered: ChatMessage[] = [{ role: 'user', content: 'a' }]
  settle(unanswered, 'stopped')
  assert.deepEqual(unanswered, [])
  const midway: ChatMessage[] = [{ role: 'user', content: 'a' }, { role: 'tool', tool_call_id: '1', content: 'r' }]
  settle(midway, 'stopped')
  assert.deepEqual(midway[2], { role: 'assistant', content: 'stopped' })
})

test('forget leaves out the long outputs of a long transcript only', () => {
  const transcript = (size: number): ChatMessage[] => [
    { role: 'user', content: 'go' },
    { role: 'tool', tool_call_id: '1', content: 'x'.repeat(size) },
    { role: 'tool', tool_call_id: '2', content: 'ok' },
  ]
  const short = transcript(10_000)
  forget(short)
  assert.deepEqual(short, transcript(10_000))
  const long = transcript(70_000)
  forget(long)
  assert.match(long[1].content as string, /run the command again/)
  assert.deepEqual([long[0], long[2]], [transcript(0)[0], transcript(0)[2]])
})

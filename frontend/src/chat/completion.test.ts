import assert from 'node:assert/strict'
import { afterEach, test } from 'node:test'
import { CompletionError, errorText, sseData, streamCompletion } from './completion.ts'

const realFetch = globalThis.fetch
afterEach(() => {
  globalThis.fetch = realFetch
})

function body(...parts: Array<string | Uint8Array>): ReadableStream<Uint8Array> {
  const encoder = new TextEncoder()
  return new ReadableStream({
    start(controller) {
      for (const part of parts) controller.enqueue(typeof part === 'string' ? encoder.encode(part) : part)
      controller.close()
    },
  })
}

async function collect(stream: ReadableStream<Uint8Array>): Promise<string[]> {
  const out: string[] = []
  for await (const data of sseData(stream)) out.push(data)
  return out
}

test('sseData joins events cut anywhere, CRLF and multi-byte characters included', async () => {
  const [head, tail] = [new TextEncoder().encode('data: é').slice(0, 7), new TextEncoder().encode('data: é').slice(7)]
  assert.deepEqual(await collect(body('da', 'ta: a\r', '\n\r\ndata: b\n', '\n', head, tail, '\n\n')), ['a', 'b', 'é'])
  assert.deepEqual(await collect(body(': comment\n\nevent: x\ndata:1\ndata: 2\n\ndata: last')), ['1\n2', 'last'])
})

test('streamCompletion gives the text as it comes, then the usage', async () => {
  let sent: { url: string; body: Record<string, unknown> } | undefined
  globalThis.fetch = (async (url: string, init: RequestInit) => {
    sent = { url, body: JSON.parse(init.body as string) }
    return new Response(
      body(
        'data: {"choices":[{"delta":{"reasoning_content":"hm"}}]}\n\n',
        'data: {"choices":[{"delta":{"content":"Bon"}}]}\n\ndata: {"choices":[{"delta":{"content":"jour"}}]}\n\n',
        'data: {"choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":2}}\n\n',
        'data: [DONE]\n\n'
      )
    )
  }) as typeof fetch
  const deltas: string[] = []
  let reasoned = 0
  const result = await streamCompletion({
    baseUrl: '/xolo',
    model: 'acme/m',
    messages: [{ role: 'user', content: 'Salut' }],
    onText: d => deltas.push(d),
    onReasoning: () => reasoned++,
  })
  assert.deepEqual(deltas, ['Bon', 'jour'])
  assert.equal(reasoned, 1)
  assert.deepEqual(result, { content: 'Bonjour', toolCalls: [], finishReason: 'stop', usage: { prompt_tokens: 3, completion_tokens: 2 } })
  assert.equal(sent?.url, '/xolo/api/v1/chat/completions')
  assert.equal(sent?.body.stream, true)
  assert.equal(sent?.body.model, 'acme/m')
})

test('streamCompletion joins the pieces of tool calls', async () => {
  let sent: Record<string, unknown> = {}
  globalThis.fetch = (async (_url: string, init: RequestInit) => {
    sent = JSON.parse(init.body as string)
    return new Response(
      body(
        'data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"a","function":{"name":"shell","arguments":"{\\"command\\":"}}]}}]}\n\n',
        'data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\\"ls\\"}"}},{"index":1,"id":"b","function":{"name":"propose","arguments":"{}"}}]}}]}\n\n',
        'data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}\n\ndata: [DONE]\n\n'
      )
    )
  }) as typeof fetch
  const result = await streamCompletion({
    baseUrl: '',
    model: 'm',
    messages: [],
    tools: [{ name: 'shell', description: 'd', parameters: {} }],
  })
  assert.deepEqual(result.toolCalls, [
    { id: 'a', type: 'function', function: { name: 'shell', arguments: '{"command":"ls"}' } },
    { id: 'b', type: 'function', function: { name: 'propose', arguments: '{}' } },
  ])
  assert.deepEqual(sent.tools, [{ type: 'function', function: { name: 'shell', description: 'd', parameters: {} } }])
})

test('streamCompletion reports a refusal, and an error in the middle of the reply', async () => {
  globalThis.fetch = (async () =>
    new Response('{"error":{"message":"budget exceeded"}}', { status: 429 })) as typeof fetch
  const request = { baseUrl: '', model: 'm', messages: [] }
  await assert.rejects(streamCompletion(request), (err: CompletionError) => err.status === 429 && err.message === 'budget exceeded')

  globalThis.fetch = (async () =>
    new Response(body('data: {"choices":[{"delta":{"content":"a"}}]}\n\ndata: {"error":{"message":"upstream lost"}}\n\n'))) as typeof fetch
  await assert.rejects(streamCompletion(request), (err: CompletionError) => err.status === 0 && err.message === 'upstream lost')
})

test('streamCompletion tells a reply that ends without a finish reason', async () => {
  for (const end of ['', 'data: [DONE]\n\n']) {
    globalThis.fetch = (async () => new Response(body('data: {"choices":[{"delta":{"content":"Bon"}}]}\n\n', end))) as typeof fetch
    const result = await streamCompletion({ baseUrl: '', model: 'm', messages: [] })
    assert.deepEqual(result, { content: 'Bon', toolCalls: [], finishReason: null, usage: null })
  }
})

test('errorText reads every shape of error body', () => {
  assert.equal(errorText('{"error":"plain"}'), 'plain')
  assert.equal(errorText('{"error":{"message":"m"}}'), 'm')
  assert.equal(errorText('{}'), '')
  assert.equal(errorText(' internal error \n'), 'internal error')
})

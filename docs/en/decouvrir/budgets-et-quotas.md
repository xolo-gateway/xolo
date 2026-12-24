# Budgets and quotas

Budgets cap the spending of an organization, a team or a member. Once a cap is reached, new API requests are blocked.

> Budgets only apply to **Pay-as-you-go** providers. Subscription providers have their own plan limits.

## Budget hierarchy

Budgets work on several levels:

| Level | Description |
| --- | --- |
| Organization | Overall budget of the organization |
| Member | Personal budget of a member in the organization, all requests included |
| Member out of teams | Budget of a member for the requests they send to no team |
| Team | Envelope of a [team](../organisation/equipes.md), all its members included |
| Member in a team | Budget of a member for the requests they send to a team |

A request attributed to a team is checked against every level on its path: the organization budget, the member's, the team's and the member's in the team. It is refused as soon as one of them is reached. A request attributed to the organization alone does not read the team levels. It is checked against the member's out-of-team budget and, when the organization reserves its team envelopes, against what they leave of its budget (see [Reserving team envelopes](#reserving-team-envelopes)).

A member's budgets apply to one organization. A member of several organizations has a separate budget in each.

Each level can set a **daily**, **monthly** and/or **yearly** budget. A field left empty means "unlimited".

## Effective budget

For each period, Xolo takes the **minimum** of the budgets set:

- If the organization has a monthly budget of €100 and a member one of €50 → the member is limited to €50/month.
- If the member has no personal budget → they use the organization budget.

## Sharing the budget equally

The **Partager le budget équitablement** (Share the budget equally) option (in the organization [Settings](../organisation/parametres.md)) automatically divides the organization budget between all its members.

**Example**: an organization with €500/month and 5 members → each member has €100/month.

This rule only applies **to members without an individual quota**:

1. if a member has a personal quota → their quota is used;
2. otherwise → the shared quota (org budget ÷ number of members) is used.

> The share is recomputed automatically whenever the number of members changes.

When the organization reserves its team envelopes, Xolo shares the remainder, not the whole budget. Each member's share then caps only their out-of-team spending, and applies only to members without an out-of-team budget of their own. With €1,000/month, two teams at €400 and 4 members, each member can spend €50/month outside the teams.

A team has the same option, on its page: its envelope is then divided between its members without a budget of their own in the team.

The division is an integer one, rounded down to the millionth of the currency unit: shared between 3 members, a €1 budget gives €0.333333 to each. The remainder cannot be spent.

A team that shares its envelope but has no members left has nothing to divide: a request still attributed to it, by a bound application for instance, is bounded by the whole envelope.

## Distribution between levels

The budget of an organization constrains those of its teams, and the budget of a team those of its members, following the **distribution** rule chosen on the parent level. The rule applies when a budget is saved, a child's as well as the parent's:

| Rule | Effect |
| --- | --- |
| **Libre** (Free) | No constraint: only the limits checked on each request apply. Default rule of a team. |
| **Plafonnée** (Capped) | Each child budget is at most the parent's, period by period. Their sum may exceed it. |
| **Partagée** (Split) | The sum of the child budgets does not exceed the parent's, period by period: the envelope is really shared. Rule offered for a new organization budget. |

Lowering a parent budget is therefore refused if the child budgets already saved no longer fit in it: lower them first.

A child without a budget of its own for a period is not constrained: it stays bounded by the parent on each request.

### Reserving team envelopes

Requests with no team are common: the builtin **Member** role grants the organization's models, and applications bound to no team are charged to the organization alone. Without a reservation, that spending eats the budget the organization promised to its teams.

When the organization budget uses the **split** distribution, the envelopes of its teams are reserved:

- on save, the team envelopes, the members' out-of-team budgets and the budgets of the applications bound to no team add up to at most the organization budget. A member's personal budget, which also covers their spending in teams, takes no share: it is only capped by the organization budget;
- on each request with no team, Xolo compares the organization's out-of-team spending with the remainder, that is the organization budget minus its team envelopes. Once the remainder is reached, requests with no team get a `429`, and the teams keep spending their envelopes. A member without an out-of-team budget, in an organization that does not share its budget, has no other out-of-team limit than this remainder, common to all.

**Example**: an organization at €1,000/month, two teams at €400. The remainder is €200. Once €200 is spent outside the teams, members must go through a team, and each team can still spend its €400.

Binding an application to a team, or unbinding it, moves its budget from one side of the sum to the other, so Xolo checks that change too.

A configuration saved before this rule may exceed it. The organization's Budget page flags it, and Xolo only refuses the saves that make the overrun worse.

The guarantee is an envelope, not a strict reservation. Xolo compares the spending already recorded: the request that crosses a limit goes through, as do concurrent requests while the counter stays under the limit, and the totals cache allows up to `XOLO_STORAGE_DATABASE_CACHE_QUOTA_TTL` of lag between replicas.

## Reading your own budget

A user reads their own budget in an organization with `GET /api/v1/quota?organization=<orgID>`. The route accepts the same authentications as the proxy: user token, OIDC ID token or session. An application can therefore show its users their consumption by relaying their ID token.

The response covers the user level, that is the budget checked against the user's own counter:

- their personal quota when they have one (`"source": "personal"`);
- otherwise their share of the organization budget, when the organization shares it equally without reserving its team envelopes (`"shared"`);
- otherwise no budget (`"none"`).

The `out_of_team` field describes their out-of-team budget the same way, checked against their out-of-team spending only: their out-of-team budget when they have one (`"personal"`), otherwise their share of the remainder when the organization reserves its team envelopes and shares its budget (`"shared"`), otherwise none (`"none"`).

The `teams` field lists the teams the user is an active member of in the organization. For a token bound to a team, only that team appears. Each entry gives two budgets, each checked against its own counter:

- `team`: the team's budget, checked against the whole team's spending;
- `member`: the user's budget in the team, checked against their own spending in the team. It is their member budget when they have one (`"member_source": "personal"`), otherwise their share of the team budget when the team shares it equally (`"shared"`), otherwise none (`"none"`).

The `subscriptions` field gives, for each provider billed by subscription, the user's share of each constraint of the plan. These are the values the gateway enforces, the same as the gauges of the [dashboard](../utilisation/tableau-de-bord.md):

- for a rolling or fixed window (`"kind": "rolling_window"`): its length (`window_seconds`), the user's consumption and share in tokens (`tokens`) and in value (`value`, in millionths of the provider's currency), what is left, the rule that produced the share (`mode`), the number of active users and members it is computed over (`allocation`), and when it frees up: `resets_at` for a fixed window, `frees_up_from` for a rolling one;
- for a concurrency limit (`"kind": "concurrency"`): the user's requests in flight and their share of simultaneous requests;
- `exhausted` when the provider has refused the plan for the time being.

When active users could not be counted, `allocation.degraded` is `true`: the gateway then shares among all members, which gives the narrowest share, and that is the one returned. These figures are reused for at most 15 seconds, since computing them reads the consumption of every constraint. When one of these reads fails or takes more than 10 seconds, `subscriptions_complete` is `false`: `subscriptions` then holds only what could be read, sometimes nothing, which does not mean that the organization has no subscription.

The organization budget has its own counter and is not returned: it may therefore block a request before the user's budgets do.

When the organization budget is lower than the user's, requests stop at the organization's figure: `remaining` is then only an upper bound, and the refusal can be reported at the user level (`User daily budget exceeded`, for instance), since the user's counter is checked against the lower of the two.

```json
{
  "organization_id": "00000000-0000-0000-0000-000000000102",
  "source": "personal",
  "currency": "EUR",
  "periods": {
    "daily":   {"budget": 1000000, "spent": 120000, "remaining": 880000, "resets_at": "2026-10-14T00:00:00+02:00"},
    "monthly": {"budget": null, "spent": 2400000, "remaining": null, "resets_at": "2026-11-01T00:00:00+01:00"},
    "yearly":  {"budget": null, "spent": 9800000, "remaining": null, "resets_at": "2027-01-01T00:00:00+01:00"}
  },
  "out_of_team": {
    "source": "none",
    "periods": {
      "daily":   {"budget": null, "spent": 40000, "remaining": null, "resets_at": "2026-10-14T00:00:00+02:00"},
      "monthly": {"budget": null, "spent": 900000, "remaining": null, "resets_at": "2026-11-01T00:00:00+01:00"},
      "yearly":  {"budget": null, "spent": 3100000, "remaining": null, "resets_at": "2027-01-01T00:00:00+01:00"}
    }
  }
}
```

Amounts are in millionths of the currency unit. `budget` and `remaining` are `null` when the period is unlimited, and `remaining` never goes below zero. `spent` counts the user's spending in the organization since the start of the period, excluding usage covered by a subscription. Periods follow the server's time zone.

The organization is chosen in this order:

1. the token's organization, for a token bound to one;
2. otherwise the `organization` parameter;
3. otherwise their oldest still-active organization. A person in several organizations names the one they want in the `organization` parameter: the gateway charges a request without an organization token to the organization its model names.

A user who is a member of no organization gets `400`. If their organizations could not be read, the gateway charges none, and a call without the parameter also gets `400`: pass `organization` then. An organization they are not an active member of, or one other than the token's, gives `404`. An application token gets `403`, since its budget is the application's. No permission is required: everyone reads only their own budget.

`GET /api/v1/me/usage` returns the same response for each of the user's active organizations, in an `organizations` array. A token bound to an organization only sees that one, and nothing if the user is no longer a member of it. An application token receives `403`.

Like `GET /api/v1/models`, these two routes are not subject to the per-IP rate limit. Applications often call them from a single address for all their users. Their full description is in the [OpenAPI description of the API](../reference/api.md).

## Related permissions

| Action | Required permission |
| --- | --- |
| View budgets | `quota:read` |
| Edit budgets | `quota:write` |

See the [Budget](../organisation/budget.md) tutorial for the steps.

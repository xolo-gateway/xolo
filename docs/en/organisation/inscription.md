# Enrollment rules

## What is an enrollment rule?

An enrollment rule makes an identity a member of your organization at sign-in, with no invitation and no administrator action. It pairs a condition, on the email domain or an OIDC claim, with a role.

A rule also applies to OIDC tokens presented directly to the API: a chat application passing the token of each person has nothing else to do.

## Reaching the rules

1. Go to your organization: `/orgs/{slug}/`
2. Click **Enrollment rules** in the admin menu

> **Note**: reading the rules takes `invites:read`, managing them `invites:write`, on the whole organization.

## Creating a rule

| Field | Description |
|-------|-------------|
| **Name** | To find it in the list |
| **Condition** | Email domain or OIDC claim |
| **Claim name** | For a claim condition, for example `groups` |
| **Domain or value** | `example.org`, or the expected value of the claim |
| **Role** | Role of the new member: any role of the organization but Owner |
| **Enabled** | A disabled rule no longer applies |

## Approval by a platform administrator

A rule an organization administrator creates stays **pending approval** and does not apply. A platform administrator checks that the domain or the claim belongs to the organization, then approves it from **Enrollment approvals** in the platform console (`/admin/enrollment-rules`) or from the rules page of the organization.

Changing the condition of an approved rule (kind, claim name, domain or value) or its role puts it back to pending: the approval covers whom the rule enrolls and the role it grants. Changing its name, or enabling it, needs no new approval. A rule a platform administrator creates or changes is approved at once, and so is a rule the provisioning API writes, unless it sends `"approved": false`.

Without this approval, an organization administrator could bring into their organization the accounts of another company or of the whole identity provider, and disclose their data with no legal basis.

### Email domain

The rule only applies to an email the identity provider asserts as verified (`email_verified`). The domain is compared as is: `example.org` does not cover `sub.example.org`.

The domains of mailbox providers open to anyone (`gmail.com`, `outlook.com`, `proton.me`, `orange.fr`…) are refused: their accounts have nothing in common with the organization.

### OIDC claim

The value must equal the claim, or one of its values for a list such as `groups`. A boolean compares with `true` or `false`.

Claims are only read for a provider proving its issuer: on GitHub, the account holder writes their profile themselves. Rules only take them into account for OIDC providers, Gitea with a discovery document, and Google. At an interactive sign-in, only the values rules compare are kept in the session cookie: nothing else the provider asserts is stored. Those that do not fit (1 KiB in total, 32 values per claim) are ignored, and a warning in the server logs names them. **A claim rule therefore only applies to an open web session at its next sign-in**: a rule created, or a value it compares changed, after the person signed in finds nothing in their session until then. Domain rules are not concerned, nor are ID tokens presented to the API, whose claims are read at every request. The cookie is only encrypted when `XOLO_HTTP_SESSION_KEYS` holds an encryption key: see the [configuration](../exploitation/configuration.md). An ID token presented to the API is not stored and keeps larger claims (16 KiB, 256 values per claim); beyond that, a claim rules compare is reduced to the values they compare, and a warning names the one that still does not fit.

To enroll every account of an identity provider, use the `iss` claim with the URL of its issuer. Xolo compares the issuer the provider proved, even when the profile it returns omits the claim, as Google's does: such a rule also applies to an open web session.

## What a rule does

When an identity matches an enabled rule:

- it becomes a member of the organization, with the role of the rule;
- the account its sign-in creates is activated, even with `XOLO_HTTP_AUTHN_ACTIVE_BY_DEFAULT=false`; an inactive account that already existed stays inactive, as an administrator may have deactivated it;
- the event `member.enrolled` is recorded in the events explorer.

## Informing the member

A person a rule enrolled agreed to nothing: they are told. At their next sign-in to the web UI, the first page they open sends them to **My enrollments** (`/profile/enrollments`), which names the organization and the rule, and says that the administrators of the organization see their name, email and usage. They confirm they read it there, and can **leave** at any time an organization a rule enrolled them in. Its rules do not enroll them again; an administrator can still invite them. A member who became owner of the organization has to hand that role over first.

## A rule acts once per account

**What an administrator changes afterwards prevails over the rule.** A member removed from the organization does not come back at their next sign-in, even through another rule of the organization, and a deactivated account stays deactivated.

An existing member keeps their role and status, suspended included: the rule neither changes them nor activates the account.

A rule created later applies to existing accounts at their next sign-in. Changing a rule does not replay it on the accounts it already handled. Deleting a rule keeps the members it enrolled, and the organization remembers them: a rule created again does not bring back those an administrator removed.

## Limits

- A changed rule can take up to 30 seconds to apply on the other replicas.
- A custom role can not be deleted while a rule grants it: change or delete the rule first.
- When members or memberships belong to the control plane (`XOLO_OWNERSHIP`), rules do not apply and their pages are hidden.
- With several tenants, a rule only concerns the tenant of its organization.
- A rule that fails at the sign-in creating an account is retried on the following requests. After an hour it no longer activates that account: an administrator then has to.

## Data kept

For every account a rule acted on, the table `enrollment_applications` keeps the identifiers of the rule, the organization and the account, the membership created, the enrollment date and the date the person was told. It holds no email and no claim. It is kept as long as the account and the organization exist, also after the member leaves or the rule is deleted: that is what keeps a rule from enrolling again a removed member. It goes with the account or the organization. `enrollment_pending_activations` only holds the identifier of an account a rule still has to activate: it goes once the account is activated, or at the latest ten minutes after the hour during which a rule may still activate it, when a sweep removes the older rows.

Rules can also be managed through the [provisioning API](../exploitation/provisioning.md#business-resources).

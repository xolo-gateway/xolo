# Governance

This document describes how the Xolo project is run and how decisions are
made. A French translation is available in
[`docs/fr/projet/gouvernance.md`](docs/fr/projet/gouvernance.md); the English
version is authoritative.

Xolo is carried by the **Xolo association**, a French non-profit association
(loi 1901) founded on 6 November 2026. The association holds the project's
common assets and organizes the cooperation between the companies, the
contributors and the users who build on Xolo. It does not develop the
software itself: technical decisions belong to the **Technical Steering
Committee** (TSC), under the rules set out in this document.

## The association

The association's statutes give it four jobs: hold and protect the Xolo name,
logo, domain names and public accounts; administer the common infrastructure
(the Git organization, continuous integration, package registries, signing
keys); promote the project; and make sure it stays published under the GNU
AGPL or a free-software license guaranteeing equivalent freedoms.

It gathers its members in three colleges:

- **Consortium members**: companies that contribute substantially and
  durably to Xolo and have signed the partnership agreement that binds them.
  The founding members are [Cadoles](https://www.cadoles.com) and
  [BeeWii](https://beewii.fr).
- **Contributor members**: individuals who contribute to the project,
  maintainers and committers among them.
- **User members**: individuals or organizations that use Xolo or support
  its purpose.

The board of directors has one seat per consortium member, two seats elected
by the contributors and one seat elected by the users. Consortium members can
never hold more than half of the seats. The current board and its officers
are listed in [MAINTAINERS.md](MAINTAINERS.md).

The board adopts the trademark policy, rules on trademark license requests,
approves common expenses and statements published in the project's name, and
designates the administrators of the common infrastructure. A small set of
**protected decisions** belongs to the general assembly and requires, on top
of a two-thirds majority, the unanimity of the consortium members: changing
the license, transferring the trademark, a main domain name or the Git
organization, admitting or removing a consortium member, abandoning the
project, dissolving the association.

Being a member of the association, at any college, confers no role in the
project. Becoming a committer, a maintainer or a TSC member follows the
rules below, and nothing else.

To join, write to the address listed in [MAINTAINERS.md](MAINTAINERS.md),
stating the college you apply for.

## License commitment

Xolo is distributed under the GNU Affero General Public License version 3
([AGPL-3.0](LICENSE.md)) and will remain so. The project will not publish a
proprietary edition and will not adopt dual licensing.

The only license change the project allows itself is a switch to a later
version of the GNU AGPL, or to a free-software license guaranteeing
equivalent freedoms. That switch is a protected decision of the association,
and it also requires the authorization of every rights holder. A
proprietary edition and dual licensing are excluded outright by the
association's statutes: that commitment is what the community can build on.

Plugins are a separate matter. The plugin SDK (`pkg/pluginsdk`) is
distributed under the Apache License 2.0, and [LICENSE-EXCEPTION](LICENSE-EXCEPTION)
lets plugins that talk to Xolo through its gRPC interface ship under any
license. The core stays copyleft; the plugin boundary is open.

The Xolo name and logo are trademarks, held by William Petit, who has
promised to transfer them to the association. Their use is governed by
[TRADEMARK.md](TRADEMARK.md).

Contributors keep the copyright on their contributions. The project uses the
[Developer Certificate of Origin](DCO), not a contributor license agreement:
nobody is asked to assign or exclusively license their rights to the project
or to the association.

## Roles

**User.** Uses Xolo, reports bugs, proposes changes, takes part in
discussions.

**Contributor.** Has at least one merged contribution, of any kind: code,
documentation, translation, triage.

**Committer.** May merge pull requests. Named by the TSC.

**Maintainer.** Holds decision responsibility over all or part of the
project: roadmap, arbitration, releases, security response. Named by the
TSC.

**TSC member.** Sits on the Technical Steering Committee, described below.

Access to the committer and maintainer roles is public and based on:

- the quality and regularity of contributions;
- the ability to review the work of others;
- knowledge of the project;
- compliance with the security rules and the code of conduct;
- the ability to act in the general interest of the project.

Working for a consortium member, or funding the project or the association,
confers no role by itself. Current role holders are listed in
[MAINTAINERS.md](MAINTAINERS.md).

## Technical Steering Committee

The TSC is the technical authority of the project. It:

- defines the architecture and runs the technical roadmap;
- adopts the development standards;
- names committers and maintainers;
- approves RFCs and structural dependencies;
- sets the compatibility, security and maintenance policies, including the
  supported branches and their end of life;
- authorizes official releases and sets the release manager schedule.

It has three seats:

- one maintainer put forward by Cadoles;
- one maintainer put forward by BeeWii;
- one **community seat**, held by a maintainer who is neither employed by
  nor an officer of a consortium member.

These three seats are the whole committee. Joining the consortium gives a
company no right to a seat; adding, removing or changing the rules of a
seat, including a seat for a new consortium member, goes through the RFC
process for this document. Replacing the holder of a seat does not.

When the holder of the Cadoles or the BeeWii seat leaves it, that consortium
member puts forward a contributor to replace them; the seat stays vacant
until then. The TSC names the person a maintainer if they are not one
already, by lazy consensus, and they take the seat. A company that leaves the
consortium loses its seat.

The community seat is elected for two years by the contributors who had a
contribution merged in the twelve months before the election opens. The TSC
publishes the list of voters when it opens candidacies. Until the vote
starts, anyone may ask for a missing name to be added: the name is added
when the repository shows a merged contribution of that person within the
window, and any refusal is published with its reason. The list closes when
the vote opens.

The TSC opens the election publicly as soon as a maintainer meets the
criteria of the seat, and again at the end of each term.
Candidacies stay open for at least fourteen days and the vote for at least
seven; the candidate with the most votes cast is elected. A seat left vacant
before the end of a term is filled by a new election, for a full term. Until
a maintainer meets the criteria, the seat stays vacant; naming committers
and maintainers outside the consortium members is how it gets filled.

The initial members were designated by the association's board. Current
members are listed in [MAINTAINERS.md](MAINTAINERS.md).

TSC members act in the interest of the project, not of their employer or
their clients. Each declares in writing, on taking office and whenever it
changes, any link with a consortium member, a client or a competitor of the
project, and abstains from a decision that directly concerns them, their
employer or a client they declared.

The TSC decides by lazy consensus, like the rest of the project. When
consensus does not emerge, it votes. Members who abstain under the rule above
are not counted; a decision needs the votes of more than half of the members
who take part, and at least two votes in favour. Without that, including
when abstentions leave a single member able to vote, the disagreement
procedure below applies. It
publishes its non-confidential decisions, with their reasons, in the project
repository.

## Until the first stable release

Until Xolo publishes its first stable release (version 1.0.0), William Petit
([@Bornholm](https://github.com/Bornholm)), who founded the project, remains
its **lead maintainer** and its **release manager**.

As lead maintainer, he chairs the TSC and coordinates the technical roadmap
and the work of the maintainers, within the powers this document gives the
TSC. As release manager, he prepares and publishes every release; each one
still needs the approval of at least one other maintainer.

Both roles end on their own with the first stable release, without a change
to this document. The release manager role then starts rotating between the
consortium members.

If he is unavailable before then, the association's board records it,
either at his request or when he has not answered the TSC for thirty days.
The TSC then designates a maintainer to hold both roles in the interim; if
it has not done so within fourteen days, the board designates one at once,
without going through the disagreement procedure. The interim ends when the
board records that he is available again, or with the first stable release.

## Decision making

Day-to-day decisions are made by lazy consensus, in public. A proposal
published in the project's discussion channels is considered accepted if it
has raised no motivated objection after **three working days**.

An objection must state:

- the risk identified;
- the technical elements it rests on;
- an alternative, or the conditions under which it would be withdrawn.

Structural decisions go through a public RFC, open for comments for at least
**seven working days**, and are approved by the TSC. Are considered
structural, among others:

- a major evolution of the architecture;
- a compatibility break, including breaking changes to the plugin gRPC
  interface (`pkg/pluginsdk/proto/plugin.proto`);
- the addition of a central dependency;
- a change of data format;
- a significant change to the security model;
- the removal of a public feature;
- the creation or removal of a main component;
- changes to this document or to the licensing regime of the plugin
  interface and SDK (`pkg/pluginsdk`), which stay open for at least
  **thirty days**.

When a technical disagreement persists:

1. the positions are written down in the RFC, and a consultation of seven
   working days is opened;
2. the TSC looks for a reversible or experimental path;
3. failing that, the association's board may appoint an independent expert,
   whose opinion is advisory;
4. as long as no decision is reached, the status quo holds, for sixty days
   at most; after that, the board decides or refers the matter to the
   expert.

In a security emergency, the security team may take the protective measures
the situation requires. The TSC reviews them as soon as the confidentiality
of the incident allows. Whatever the outcome, decisions and their reasons
are published.

## Development rules

- No change reaches a protected branch without review; the author of a
  contribution is never its only approver.
- Mandatory automated tests must pass.
- Structural changes reference an RFC or an architecture decision.
- Commits identify their author and origin (see the DCO in
  [CONTRIBUTING.md](CONTRIBUTING.md)).
- Security fixes follow [SECURITY.md](SECURITY.md).

## Releases

A release is official when it is built from the official repository, follows
the release process, passes the automated checks, carries a version number
and release notes, is signed or attested, and is approved by the release
manager and at least one other maintainer.

From the first stable release on, the release manager role rotates between
the consortium members on a schedule set by the TSC. Until then, it is held
by the lead maintainer (see above).

A modified distribution published by anyone, consortium members included,
must make it possible to identify its differences from the official release.

## Funded development

Anyone may fund the development of a feature, a consortium member's client
as much as anyone else. Funding confers no automatic right to integration in
the core, to inclusion in a given release, to a change of technical
standards, to a maintainer role, or to functional exclusivity. Funded
developments follow the same contribution process as everything else.

Extensions specific to one company must be clearly identifiable as such, and
may not be presented as official components without the TSC's approval.

## Security

Vulnerabilities are reported privately and handled under coordinated
disclosure by a restricted security team, which includes at least one
authorized representative of each consortium member. Information about an
unpublished vulnerability is confidential, and nobody may refer to it,
commercially or otherwise, before the advisory is published. See
[SECURITY.md](SECURITY.md).

## Common infrastructure

The association holds, or failing that administers, the project's common
infrastructure. Every critical piece of it has at least two administrators
from distinct consortium members, mandatory multi-factor authentication,
secrets kept in a secure manager, documented recovery procedures and an
access review at least once a year. No single member must be able to make
the project durably inaccessible.

## Changes to this document

Substantial changes go through the RFC process above, with the thirty-day
comment period, and are approved by the TSC. The license commitment above is
not subject to this process: it is a protected decision of the association,
which also requires the authorization of every rights holder.

This document stays consistent with the association's statutes and with the
partnership agreement between the consortium members. Where they conflict,
the statutes prevail on the association and the assets it holds, and the
partnership agreement on the obligations between consortium members.

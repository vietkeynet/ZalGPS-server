# ZalGPS repository identity and CI transition — 2026-12-03

Server already has the correct canonical name `vietkeynet/ZalGPS-server`.
Client and SDK retain legacy repository names until compatibility gates pass.
All three are public forks. GitHub descriptions, homepage documentation
links and topics now identify ZalGPS. Preserve upstream license/notices.

Public fork visibility cannot be independently changed. Before detaching
or migrating to a standalone private repo, preserve refs, issue/PR history,
release assets, CI evidence, runner registrations, secrets metadata and
deployment access. No delete, transfer, detach or cutover in this checkpoint.
A git mirror alone does not preserve GitHub metadata or artifacts.

Do not change Go module imports or canonical repository workflow guard
without dependency review. Coordinate client fixed APK release URLs,
SDK submodule access, automation, OMP and deployment references. Never
embed GitHub tokens in a distributed APK. Private Actions usage depends
on owner compute/storage allowance. Keep hosted CI while public; evaluate
dedicated isolated self-hosted Linux for Go/Flutter/web jobs if private.
Retain macOS selectively for iOS. Preserve disposable PostGIS/container
coverage and verified resource/trust gates. No NVMe512, privileged
untrusted public PR jobs, or production changes.

[Client migration plan](https://github.com/minhtuancn/traccar-client/blob/feat/parallel-p1-p3/docs/REPOSITORY_CI_MIGRATION.md).
GitHub Docs: [fork visibility](https://docs.github.com/en/pull-requests/reference/forks),
[rename](https://docs.github.com/en/repositories/creating-and-managing-repositories/renaming-a-repository),
[Actions billing](https://docs.github.com/en/actions/concepts/billing-and-usage).

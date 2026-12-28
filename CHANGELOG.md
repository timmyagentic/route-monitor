# Changelog

## [Unreleased]

- Verify the notarized app and sandboxed widget before packaging the router helpers.

- **Contributor guide.** Clarify when to open a pull request and how to continue local work in the same worktree.

## [0.3.2] - 2026-12-20

- Retain UTC hourly and daily counters beyond the detail window. Add passive timeline, resource and disk evidence, low-space rollups and explicit gaps to read-only Agent queries.

## [0.3.1] - 2026-12-19

- Back off independently after failed handshakes and dropped WebSockets, including immediate disconnects. Reset only after a minute of stability, cap the wait at one minute, and coalesce repeated dial failure marks.

## [0.3.0] - 2026-12-19

- Retain passive connection context, ordered chains, sanitized error fragments and collection gaps. Add a read-only JSON query CLI and project Skill for evidence retrieval, including legacy history. Manual tests and correction opt-in stay separate.

## [0.2.0] - 2026-12-19

- Default to passive streams. Require an explicit click per test round and opt-in for automatic rule changes. Remove gateway pings and latency from both widget sizes.

- Guard automatic domain corrections against fixed routes, selector drift and unrelated DNS changes. Show separate collection, probe, publication and verification evidence. Include the existing macOS widget.

- Add a manual path launcher with offline history and no automatic scheduling.

- Add isolated fixed-exit path comparisons and seven-day correction diagnostics. Verify inbound rules and support opt-in router DNS for mixed policies.

- Move official website maintenance and deployment to the shared websites repository.

- Restore the original case presentation, screenshots, and installation controls on the website.

- Let the website fill the browser width and adapt its opening layout to the available height, including wide monitors and phone orientations.
- Download the current macOS release from the website and inspect a recorded direct-route error in the homepage case study.

## [0.1.1] - 2026-10-31

- Separate bounded, restart-safe verification from discovery quotas; remove global correction spacing, confirm after 30 seconds, resume legacy budget waits, and clarify queue/verification status.
- Classify negative DNS answers even when an ancillary SOA mailbox cannot be represented by the DNS parser, preserving response and public-address checks.


- Standardize squash PR merging and automatic remote task-branch deletion while retaining local branches and worktrees for the existing archive workflow.
- Show the real web interface with fictional network data, improve mobile installation text, and add a share preview and a single portfolio footer.

- Add matching README/website Agent installation prompts and a guide covering verified releases, local credential entry and background observation acceptance.

- Point the Clash Verge Monitor website link to its renamed canonical domain.

- Update the related-project website link label to Clash Verge Monitor.

- Include the MIT project notice in future distribution ZIPs and inside the macOS app.

- Add the project MIT license and document the separate third-party code and font licenses.


- Refresh the product website with the timmyagentic visual style while preserving installation, download and documentation paths.

- Add the public Route Monitor website with download, setup, correction boundaries and deployment configuration.

## [0.1.0] - 2026-10-20

- Start the first GitHub release at 0.1.0, consolidating earlier internal builds.
- Add GitHub pull request protection, Linux and macOS CI, release checks, and contributor rules adapted from QuotaMonitor.
- Add evidence-driven correction in both directions between direct and proxy routes, with two separated probe rounds and protected manual/device policy.
- Track cloud publication, router loading, path verification and new real-connection evidence separately; support scoped rollback.
- Limit automatic probing to 24 rounds and new rule additions to 20 per Beijing calendar day. Preserve paused legacy batches on upgrade.
- Distribute a signed universal macOS application and Linux arm64/amd64 bridge helpers. This package is not Apple-notarized.

// Package install implements the root-run installer (`./VLX_PathFlow install`, no sudo),
// mirroring VLX_ChatBridge's installer: creates /opt/VLX_PathFlow, copies binaries and static assets,
// merges .settings templates without clobbering user edits, creates/selects the dedicated unprivileged user,
// initializes SQLite, sets ownership, and installs/enables systemd units.
package install

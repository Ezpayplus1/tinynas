# TinyNAS 0.7.0: plugins

## Goal
Add what a home NAS needs, without costing memory, USB space or open ports for people who don't use it

## Approaches considered
1. **Our own packages, run in a sandbox by nasd (chosen)**: uses the kernel's namespaces and cgroups directly, with no extra program in the image.
   In exchange we must package programs ourselves and can't use apps from elsewhere as they are
2. Docker or containerd: many apps to choose from, but the image and memory become several times larger than the whole system
3. Build everything into nasd: the simplest, but a bug in an extra would bring down the whole NAS and reach all data

## Decisions
- Plugins and their data are in the pool as separate subvolumes. Restore points don't keep plugin databases, and moving the disks to a new machine moves everything
- nasd holds the web ports and checks access. A plugin only gets a unix socket, so it never sees passwords or cookies and needs no sign-in of its own
- A missing share stops the plugin, so that a sync or backup program never thinks all files were deleted
- A new version that asks for more rights stays off until the admin confirms
- When one disk is missing, all plugins stop. Keeping files safe comes first
- When memory runs out, plugins are killed before the main system

## Not in this version
A plugin store, automatic plugin updates, package signatures, plugins that talk to each other

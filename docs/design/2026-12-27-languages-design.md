# TinyNAS 0.14.0: English by default, other languages by choice

## Goal
The program and everything around it (pages, messages, notifications, plugins, installer, documentation, code) is in English from the start, and anyone can switch to Thai. Adding another language must not need code changes

## Approaches considered
1. **English text as the key, one dictionary file per language, chosen on the server (chosen)**: the code reads normally, a missing translation falls back to English, and pages arrive already in the right language
2. Short codes such as `disk.missing`: common in large projects, but the code is harder to read and a missing entry shows the code to the user
3. Separate pages per language: the simplest to serve, but every fix has to be made twice

## Decisions
- The order is: this browser's choice (a cookie), then the NAS language, then English. The browser's own language is ignored, so everyone sees the same NAS until they choose
- The admin page changes the NAS language. The file page only changes that person's browser
- Go code makes messages in English. They are translated at the edge, when sent to a browser or a phone. Notifications are sent in the NAS language, and the history is kept in English and translated when viewed
- Names written to disk (folders, files) are always English, so they don't change with the language
- Plugins carry their translations in `plugin.json`. Older TinyNAS versions ignore that field
- After updating from 0.13 the NAS is in English until someone switches. It doesn't guess
- Tests check that every text has a translation and that no translation is left over

## Not in this version
Right-to-left languages, languages without a full translation file, translated kernel and system command output

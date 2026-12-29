# Release Notes

Add a `vX.Y.Z.md` file for each release tag. Pushing a matching `v*` tag automatically uses this file as the release body in `.github/workflows/release.yml`.

Guidelines:

- Write in concise, user-facing English.
- Focus on what users can do, notable improvements, and important heads-ups — skip internal refactors and CI details.
- If no matching file exists, GitHub falls back to auto-generated release notes.

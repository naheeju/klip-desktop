# Contributing

Thanks for wanting to help. Klip is a small personal project, so the rules are short.

## Before you start

- **Bugs:** open an issue with your distro, desktop environment, Android version, what you did and what happened. Remove anything private from logs and screenshots, including pairing QR codes.
- **Bigger changes:** open an issue first, so you don't spend time on something that may not be merged.
- **Small fixes:** just send a pull request.

## Making a change

1. Fork the repo and create a branch.
2. Keep each pull request about one thing.
3. Follow the existing structure: `domain` and `clip` don't import `internal`, and adapters don't import each other.
4. Run the tests:

   ```bash
   make test
   go test -tags "desktop production" ./...
   make vet
   ```

5. Write commit messages like `fix(clipboard): ...` or `feat(desktop): ...`.

Never log clipboard contents or write them to disk.

## Terms

Klip is licensed under the [PolyForm Noncommercial License 1.0.0](LICENSE). You can use, change and share it for noncommercial purposes. Commercial use isn't allowed.

By sending a contribution, you confirm that you wrote it (or have the right to submit it) and you agree to release it under the same license.

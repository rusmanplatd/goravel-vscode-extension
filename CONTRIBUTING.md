# Contributing to Goravel for VS Code

Thank you for your interest in contributing to **Goravel for VS Code** (`goravel-vscode` & `goravel-lsp`)!

## Prerequisites

- **Go**: 1.26+ (see `server/go.mod`)
- **Node.js**: 22+ / npm

## Local Setup & Verification

```bash
npm ci

# Go language server checks & tests
npm run vet:server
npm run test:server
npm run test:server:race

# TypeScript client & script tests
npm run typecheck
npm run test:client
npm run test:scripts

# Build extension & bundled goravel-lsp binary
npm run build
```

To launch the extension in a development host, open the repository in VS Code and press **F5**.

## Pull Request Guidelines

1. Fork the repository and create a branch from `master`.
2. Use conventional commit messages (`feat: ...`, `fix: ...`, `refactor: ...`, `docs: ...`, `test: ...`) and sign all commits (`git commit -S`).
3. Add or update Go (`server/`) and TypeScript (`tests/`) tests for new or changed behavior.

## License

By contributing, you agree that your contributions will be licensed under the [MIT License](LICENSE).

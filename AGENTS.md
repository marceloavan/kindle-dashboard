# AGENTS.md

Instructions for coding agents in this repository. See `README.md` for
layout, configuration, and device setup.

## Purpose

Render a 600×800 Kindle dashboard from live data and publish it to GitHub
Pages.

## Commands

Requires Go 1.26+.

```sh
go run . --out site
go run . --out site --grayscale
```

Inspect `site/dashboard.png`. `site/` is generated and gitignored.

## Deploy

GitHub Pages is public: the rendered image is world-readable. Do not put
secrets or private data in a source or the image.

Terraform in `infra/aws/` is applied only by commenting `/apply` on an
open pull request. Do not run `terraform apply` locally. See
`infra/aws/README.md`.

## Upkeep

Check that the render and Terraform workflows on `main` still succeed,
that Pages is serving a current image, and that docs still match the
code. Do not apply Terraform or rotate secrets while inspecting.

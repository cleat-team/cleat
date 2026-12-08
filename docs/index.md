# Cleat Documentation

## I want to...

- **Get started in 5 minutes** -- [Quick Start Tutorial](tutorials/quick-start.md)
- **Install an SDK (Go, Python, Rust, Java)** -- [Installing an SDK](reference/sdk-api.md#installing-an-sdk)
- **Build my first workflow** -- [Your First Workflow](tutorials/your-first-workflow.md)
- **Learn about signals and human-in-the-loop** -- [Signals Tutorial](tutorials/signals-and-human-loop.md)
- **Use plugins (LLM, Slack, webhooks)** -- [Using Plugins](how-to/use-plugins.md)
- **Test my workflows** -- [Testing Workflows](how-to/test-workflows.md)
- **Stream a model's tokens to a browser** -- [Streaming Tokens to a Client](how-to/stream-tokens-to-a-client.md)
- **Call an update on a running workflow from my app** -- [Call an Update from Your App](how-to/call-an-update.md)
- **Model an order or request that people act on over days** -- [Model a Long-Lived Entity with Human Actions](how-to/model-a-long-lived-entity.md)
- **Design an application on Cleat (runs, reads, writes, time, failure)** -- [Design an Application on Cleat](how-to/design-an-application-on-cleat.md)
- **Connect my company's identity provider (incl. SAML)** -- [Connect Any Identity Provider](how-to/connect-any-identity-provider.md)
- **Deploy to production** -- [Deploying to Production](operations/deploying-to-production.md)
- **Understand the architecture** -- [Architecture Overview](explanation/architecture.md)
- **Monitor workflows visually** -- [Web UI / Admin Dashboard](../web/README.md)
- **Understand what state a workflow is in** -- [Workflow Lifecycle](reference/workflow-lifecycle.md)
- **Retire an API key, schedule or secret without deleting it** -- [Entity Lifecycle](reference/entity-lifecycle.md)
- **Keep a derived store in step with what workflows publish (PostgreSQL)** -- [The change feed](reference/change-feed.md)
- **See the full CLI reference** -- [CLI Reference](reference/cli.md)
- **Migrate from Temporal/DBOS/Restate** -- [Migration Guides](migration/)
- **Troubleshoot common issues** -- [Troubleshooting Guide](troubleshooting.md)
- **Contribute to Cleat** -- [Contributor Guide](../CONTRIBUTING.md)

## Documentation Structure

| Section | Location | What you will find |
|---------|----------|-------------------|
| **Tutorials** | `docs/tutorials/` | Step-by-step walkthroughs for beginners. Start here if you are new to Cleat. Covers quick start, building your first workflow, and working with signals. |
| **How-To Guides** | `docs/how-to/` | Practical, goal-driven guides. Learn how to use plugins, test workflows, set up multi-tenancy, and more. |
| **Reference** | `docs/reference/` | Technical reference material: CLI commands, SDK API documentation, worker configuration flags, and database schema. |
| **Explanation** | `docs/explanation/` | Deep dives into Cleat's architecture, execution model, WASM compilation pipeline, security model, and plugin system. |
| **Operations** | `docs/operations/` | Production deployment guides, disaster recovery procedures, worker upgrades, and operational runbooks. |
| **Migration Guides** | `docs/migration/` | Step-by-step migration paths from Temporal, DBOS, and Restate to Cleat. |
| **Project** | `docs/project/` | Project roadmap, status, release process, and governance. |
| **Contributor Guide** | `CONTRIBUTING.md` | How to set up a development environment, coding standards, and the pull request process. |

## Quick Links

- [Go SDK Reference](https://pkg.go.dev/github.com/cleat-team/cleat)
- [GitHub Repository](https://github.com/cleat-team/cleat)
- [Issue Tracker](https://github.com/cleat-team/cleat/issues)
- [Discord Chat](https://discord.gg/cleat)

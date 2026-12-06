---
section: added
---
- A sharded worker reports a change feed enabled in a shard's database with one startup `ERROR`, naming all enabled shards and a disable statement for each database, then continues (MEASURED by `TestAChangeFeedSwitchedOnInAShardsDatabaseIsReportedByName` and `TestTwoShardsWithTheFeedOnAreReportedInOneErrorWithAStatementEach`, cleat#4553). See `docs/operations/change-feed.md`.

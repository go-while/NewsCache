Bug fixes:
- When the connection to a news server broke and the group selected on it
  is gone there, the next command failed even if it had nothing to do with
  that group: `GROUP` got 411 for a group that exists, `POST` got 441
  without the article being sent or queued, and `ARTICLE <message-id>` got
  403 without asking the other servers.

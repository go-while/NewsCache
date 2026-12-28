Bug fixes:
- A news server that answers ARTICLE with an article number with 430
  instead of 423 (some binary servers do): clients got 403, as if the
  server had failed, and updatenews -g gave up its step after three of
  them in a row. It counts as 423.

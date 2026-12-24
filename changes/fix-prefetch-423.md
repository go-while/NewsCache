Bug fixes:
- updatenews -g: an article the news server lists but answers with 423
  for now (as some binary servers do while they fetch it from slow
  storage) was missing from the overview for the whole group timeout.

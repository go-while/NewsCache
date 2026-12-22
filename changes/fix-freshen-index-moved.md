Bug fixes:
- In cached groups, STAT answered 423 and NEXT and LAST skipped an article
  the news server has when another client's request moved the group's cached
  range while NewsCache asked for the group's current numbers. A group
  database found damaged at that moment gave an empty list that looked
  complete. The records come from the news server then.

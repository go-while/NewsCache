Bug fixes:
* In cached groups, STAT could still answer 423 and NEXT and LAST skip an
  article the news server has, when another client's request moved the
  group's cached range at the moment the article's record was looked up,
  or when the stored article couldn't be read. The news server is asked
  then.

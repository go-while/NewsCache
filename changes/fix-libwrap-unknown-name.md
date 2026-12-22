Bug fixes:
- With libwrap, a client whose address has no name, or one that isn't its
  own, counted as a client named like its address: `LOCAL` in hosts.allow
  let in any such IPv6 client and `KNOWN` every such client, and `UNKNOWN`
  and `PARANOID` matched none. libwrap is now told that the name is unknown
  or doesn't match. Rules for addresses, networks and names are unaffected.

#ifndef __Newsgroup_h__
#define __Newsgroup_h__

#include <stdio.h>
#include <sys/stat.h>
#include <sys/types.h>
#include <sys/file.h>
#include <unistd.h>
#include <utime.h>
#include <errno.h>
#include <time.h>
#include <fcntl.h>
#include <stdlib.h>
#include <limits.h>
#include <string.h>

#include <iostream>
#include <fstream>
#include <string>

#include "config.h"
#include "Debug.h"
#include "artnum.h"
#include "ReplyBudget.h"
#include "OverviewFmt.h"
#include "wildmat.h"

// A NNTP-command must not exceed 512 characters including the
// trailing \r\n. 512 chars is a good approx for the max length
// of a newsgroup
#define MAXGROUPNAMELEN 512
#define MAXNEWSGROUPNAMELEN MAXGROUPNAMELEN

/*
 * NewsCache asks its news server for overview records and article
 * lists in steps of at most OVERVIEW_CHUNK article numbers, and only
 * for the numbers a client asked for. The spool keeps an index of the
 * newest MAX_INDEX_SPAN numbers per group at most (8 bytes each), and the
 * rest of the chunk they start in; what lies further back is passed
 * through from the news server uncached.
 */
#define OVERVIEW_CHUNK 10000ULL
#define MAX_INDEX_SPAN 10000000ULL

/*
 * The highest article number NewsCache takes from a news server; a
 * group's range is cut there (no real server comes near it). Below it,
 * "number + 1" and the chunk arithmetic can't wrap around.
 */
#define ARTNUM_LIMIT (ARTNUM_MAX - 2 * OVERVIEW_CHUNK)

// The first number of the chunk after a's, or 0 if there is none.
static inline artnum_t next_chunk(artnum_t a)
{
	artnum_t s = a / OVERVIEW_CHUNK * OVERVIEW_CHUNK;
	return s > ARTNUM_MAX - OVERVIEW_CHUNK ? 0 : s + OVERVIEW_CHUNK;
}

// The last number of the chunk that holds a.
static inline artnum_t chunk_last(artnum_t a)
{
	artnum_t n = next_chunk(a);
	return n ? n - 1 : ARTNUM_MAX;
}

// Ends a walk over the numbers of group at at when guard says so (see
// WalkGuard): logs why and throws UpstreamReplyError, so the client gets
// 403, or the connection closes after part of a list. (In RNewsgroup.cc)
void check_walk(const WalkGuard & guard, const char *group, artnum_t at);

// Changes an overview record from the news server (in our format) before
// it is stored: CServer::overviewdb drops the Xref entries of groups that
// other servers serve, as it does in articles.
class OverRecordFilter {
  public:
	virtual ~OverRecordFilter() {
	}
	virtual void filter(std::string & rec) const = 0;
};

class Newsgroup {
  protected:
	char _NewsgroupName[MAXGROUPNAMELEN + 1];
	OverviewFmt *_OverviewFormat;
	const OverRecordFilter *_RecordFilter;	// NULL: records as they come
	virtual Article *retrievearticle(artnum_t nbr) {
		return NULL;
      }

  public:
	Newsgroup(OverviewFmt * fmt, const char *name) 
	{
		size_t n = name ? strlen(name) : 0;

		_OverviewFormat = fmt;
		_RecordFilter = NULL;
		// (strncpy: GCC warns when name is another group's name)
		if (n > MAXGROUPNAMELEN)
			n = MAXGROUPNAMELEN;
		if (n)
			memcpy(_NewsgroupName, name, n);
		_NewsgroupName[n] = '\0';
		ASSERT(if (n == MAXGROUPNAMELEN && strlen(name) > MAXGROUPNAMELEN) {
		       slog.p(Logger::Error) <<
				   "Name of newsgroup too long - truncated\n";}
		);
	}
	virtual ~ Newsgroup();

	void setoverviewfmt(OverviewFmt * fmt) {
		_OverviewFormat = fmt;
	}
	OverviewFmt *getoverviewfmt() {
		return _OverviewFormat;
	}
	// The filter readoverdb applies to every record (NULL: none).
	void setrecordfilter(const OverRecordFilter * f) {
		_RecordFilter = f;
	}

#ifdef ENABLE_ASSERTIONS
	virtual void testdb(void) {
	}
#endif
	const char *name(void) {
		return _NewsgroupName;
	}
	// Whether the next group command should reopen a replacement spool
	// database. Remote groups have no file to reopen.
	virtual bool needs_reopen(bool reselect) { return false; }
	virtual void getsize(artnum_t *f, artnum_t *l) = 0;
	virtual void setsize(artnum_t f, artnum_t l) = 0;
	virtual artnum_t firstnbr() = 0;
	virtual artnum_t lastnbr() = 0;
	virtual int hasrecord(artnum_t i) = 0;
//   virtual void hasrecords(unsigned int *rlist)=0;

	virtual Article *getarticle(artnum_t nbr) = 0;
	virtual void freearticle(Article * artp) = 0;
	virtual void setarticle(Article * art) = 0;
	virtual void prefetchGroup(int lockgrp = 1) = 0;
	virtual void prefetchOverview(void) = 0;

	// An overview record from a news server is one line (RFC 3977 3.1):
	// a CR or a NUL in it becomes a space, as in an article's head
	// (Article::read). A lone CR stored and sent on would end the line
	// early for a reader that takes a CR as a line end. Also done where
	// the spool's records are printed: an older version stored them as
	// they came.
	static void scrub_over(std::string & over) {
		for (std::string::size_type i = 0; i < over.length(); i++)
			if (over[i] == '\r' || over[i] == '\0')
				over[i] = ' ';
	}

	// The header content of an HDR, XHDR or XPAT line (RFC 3977 8.5.2):
	// each TAB becomes a space, as in the overview, and so does a CR,
	// LF or NUL, which would end the line or cut it short.
	static void scrub_header(std::string & v) {
		for (std::string::size_type i = 0; i < v.length(); i++)
			if (v[i] == '\t' || v[i] == '\r' || v[i] == '\n'
			    || v[i] == '\0')
				v[i] = ' ';
	}

	virtual const char *getover(artnum_t nbr) = 0;
	virtual void setover(const std::string & over) = 0;
	// Where a walk through numbers without articles goes on: the lowest
	// listed number in [f,l] (down: the highest), 0 if none, from the
	// news server (RServer::probelisted). false: can't tell, *at is the
	// first number not known to be empty; so here (no news server).
	virtual bool probe(artnum_t f, artnum_t l, bool down,
			   const WalkGuard & guard, artnum_t * at) {
		(void) guard;
		*at = down ? l : f;
		return false;
	}
	virtual void printover(std::ostream & os, artnum_t nbr) {
		const char *o = getover(nbr);
		if (o)
			os << o << "\r\n";
	}
	// Reads overview records up to the "." line and stores them;
	// returns the highest article number read (0 for none).
	virtual artnum_t readoverdb(std::istream & is, ReplyBudget &budget,
				    artnum_t first, artnum_t last) = 0;
	virtual void printoverdb(std::ostream & os, artnum_t f =
				 0, artnum_t l = ARTNUM_MAX) {
		artnum_t i, ol;
		const char *o;
		getsize(&i, &ol);
		if (f > i)
			i = f;
		if (l > ol)
			l = ol;
		while (i <= l) {
			if ((o = getover(i++)) != NULL)
				os << o << "\r\n";
		}
	}
	/*
	 * Prints "number value" for the header in articles f to l (XHDR).
	 * With pat (XPAT), only the lines whose value matches the wildmat
	 * pat; articles without the header are left out then. With
	 * pat == hdr_all (HDR), every article; one without the header gets
	 * an empty value.
	 */
	virtual void printheaderdb(std::ostream & os,
							   const char *header,
							   artnum_t f = 0, artnum_t l =
							   ARTNUM_MAX, const char *pat = NULL) = 0;

	// "Subject" -> "Subject:", the form getfield expects
	static std::string headerfield(const char *header) {
		return std::string(header) + ':';
	}
	static bool headermatch(const std::string & value, const char *pat) {
		return !pat || pat == hdr_all || wildmat(value.c_str(), pat);
	}
	// The pat of HDR (RFC 3977 8.5), told apart by its address.
	static const char hdr_all[];
	// Prints the line of article i for printheaderdb; fld is NULL when
	// the article has no such header.
	static void headerline(std::ostream & os, artnum_t i,
			       const std::string * fld, const char *pat) {
		if (fld) {
			if (!headermatch(*fld, pat))
				return;
			if (fld->find_first_of(std::string("\t\r\n\0", 4)) ==
			    std::string::npos) {
				os << i << " " << *fld << "\r\n";
			} else {
				std::string v(*fld);
				scrub_header(v);
				os << i << " " << v << "\r\n";
			}
		} else if (!pat) {
			os << i << " (none)\r\n";
		} else if (pat == hdr_all) {
			os << i << " \r\n";
		}
	}
	virtual void printlistgroup(std::ostream & os, artnum_t f =
				    0, artnum_t l = ARTNUM_MAX) = 0;
};

#ifdef _INCLUDE_NewsgroupIter_
class NewsgroupIter {
  protected:
	Newsgroup * _ng;
	artnum_t i;
	int lck;

  public:
	NewsgroupIter()
	{ }

	NewsgroupIter(Newsgroup * ng) {
		_ng = ng;
	}

	void attach(Newsgroup * ng) {
		_ng = ng;
	}
	void first() {
		i++;
	}
	void next() {
		i--;
	}
	void set(artnum_t j) {
		i = j;
	}

	Article *article() {
		return _ng->getarticle(i);
	}
	OverviewRecord *overview() {
		return _ng->getarticle(i);
	}
};
#endif
#endif

/*
 * Local Variables:
 * mode: c++
 * tab-width: 4
 * c-basic-offset: 4
 * End:
 */

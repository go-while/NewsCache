/* This program is free software; you can redistribute it and/or modify
 * it under the terms of the GNU General Public License as published by
 * the Free Software Foundation; either version 2 of the License, or
 * (at your option) any later version.
 *
 * This program is distributed in the hope that it will be useful,
 * but WITHOUT ANY WARRANTY; without even the implied warranty of
 * MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
 * GNU General Public License for more details.
 *
 * You should have received a copy of the GNU General Public License
 * along with this program; if not, see <https://www.gnu.org/licenses/>.
 */
/*
 * Portions Copyright (C) 2002 Herbert Straub
 * 	post error in a cascaded configuration fixed
 * Portions Copyright (C) 2002 Herbert Straub
 * 	convert ServerStram to *_pServerStream and handle
 * 	connect/disconnect with new/delete
 */
#include "config.h"

#include <sys/types.h>
#include <sys/stat.h>
#include <sys/param.h>
#ifdef HAVE_SYS_TIME_H
#include <sys/time.h>
#endif
#include <fcntl.h>
#include <unistd.h>
#include <netdb.h>
#include <netinet/in.h>
#include <stdlib.h>
#include <stdio.h>
#include <errno.h>
#include <strings.h>
#include <time.h>

#include <iostream>
#include <fstream>
#include <string>
#ifdef HAVE_SSTREAM
#include <sstream>
#else
#include <strstream>
#endif

#include "NServer.h"
#include "RNewsgroup.h"
#include "md5.h"
#include "readline.h"

using namespace std;

#define NNTP_ISCODE(reply,code) ((reply)[0]==(code)[0] && \
                                 (reply)[1]==(code)[1] && \
                                 (reply)[2]==(code)[2])

// Temporarily use nonblocking I/O so the whole-reply deadline can stop a
// peer that dribbles even a partial line. Restore the original flags before
// the connection is reused; close it if restoration fails.
class ReplyReadGuard {
	sockstream &stream;
	bool active;
public:
	ReplyReadGuard(sockstream &s, unsigned int seconds): stream(s), active(false) {
		if (!stream.begin_reply(seconds))
			throw SystemError("cannot start upstream reply deadline", errno,
					  ERROR_LOCATION);
		active = true;
	}
	~ReplyReadGuard() {
		if (active)
			stream.end_reply();
	}
	void finish() {
		active = false;
		if (!stream.end_reply())
			throw SystemError("cannot restore upstream socket flags", errno,
					  ERROR_LOCATION);
	}
};

char nntp_hostname[FQDN_BUFSIZE];
char nntp_posting_host[FQDN_BUFSIZE];

//********************
//***   NServer
//********************
NServer::NServer()
{
	VERB(slog.p(Logger::Debug) << "NServer::NServer()\n");
	if (nntp_hostname[0] == '\0') {
		const char *fqdn = getfqdn();
		snprintf(nntp_hostname, sizeof(nntp_hostname), "%s",
			 fqdn ? fqdn : "localhost");
	}
	slog.p(Logger::Debug) << "NServer::NServer() hostname set to: "
	    << nntp_hostname << "\n";
	_OverviewFormat = NULL;
	_ActiveDB = NULL;
}

NServer::~NServer()
{
	VERB(slog.p(Logger::Debug) << "NServer::~NServer()\n");
	if (_OverviewFormat)
		delete _OverviewFormat;
	if (_ActiveDB)
		delete _ActiveDB;
	_OverviewFormat = NULL;
	_ActiveDB = NULL;
}

void NServer::freegroup(Newsgroup * group)
{
	VERB(slog.p(Logger::Debug) << "NServer::freegroup(*group)\n");
	delete group;
}

//********************
//***   LServer
//********************
LServer::LServer(const char *spooldir)
{
	VERB(slog.
	     p(Logger::Debug) << "LServer::LServer(" << spooldir << ")\n");
	init(spooldir);
}

LServer::~LServer()
{
	VERB(slog.p(Logger::Debug) << "LServer::~LServer()\n");

	delete pSpool;
	pSpool = NULL;
}

void LServer::init(const char *spooldir)
{
	VERB(slog.
	     p(Logger::Debug) << "LServer::init(" << spooldir << ")\n");

	// Config::read refuses a longer SpoolDirectory; the paths built from
	// _SpoolDirectory rely on this, so check it with assertions off too.
	if (strlen(spooldir) > MAXSPOOLDIRLEN)
		throw AssertionError("name of spooldirectory too long. longest "
				     "groupname+spooldirlength does not fit into maxpathlen",
				     ERROR_LOCATION);
	strcpy(_SpoolDirectory, spooldir);
	pSpool = new ArtSpooler(spooldir);

	if (!_OverviewFormat)
		_OverviewFormat = new OverviewFmt();
	if (!_ActiveDB)
		_ActiveDB = NULL;
}

ActiveDB *LServer::active(bool)
{
	return _ActiveDB;
}

GroupInfo *LServer::groupinfo(const char *name)
{
	VERB(slog.
	     p(Logger::Debug) << "LServer::groupinfo(" << name << ")\n");
	static GroupInfo agroup;

	ASSERT(if (strlen(name) > 512) {
	       throw
	       AssertionError
	       ("LServer::groupinfo: name of newsgroup too long\n",
		ERROR_LOCATION);}
	);

	if (_ActiveDB->get(name, &agroup) < 0)
		throw NoSuchGroupError("no such group", ERROR_LOCATION);
	return &agroup;
}

Newsgroup *LServer::getgroup(const char *name)
{
	VERB(slog.
	     p(Logger::Debug) << "LServer::getgroup(" << name << ")\n");
	if (!_ActiveDB->hasgroup(name))
		throw NoSuchGroupError("no such group", ERROR_LOCATION);
	return new NVNewsgroup(_OverviewFormat, _SpoolDirectory, name);
}

int LServer::post(Article * article)
{
//   TRACE(ctrace << "LServer::post(Article*)\n");
//   char fn[1024];
//   fstream fs;
//   int qnbr;

//   sprintf(fn,".outgoing/.qnbr");
//   fs.open(fn,ios::in|ios::out);
//   fs >> qnbr;
//   if(!fs.good()) {
//     qnbr=0;
//     fs.clear();
//   }
//   fs.seekp(0,ios::beg);
//   fs << qnbr+1 << endl;
//   if(!fs.good()) {
//     DEBUG(cdbg << "Failure on .outgoing/.qnbr\n");
//   }
//   fs.close();

//   DEBUG(cdbg << "LServer: qnbr=" << qnbr << endl << article << endl);

//   sprintf(fn,".outgoing/a%d",qnbr);
//   fs.open(fn,ios::out);
//   fs.unsetf(ios::skipws);
//   fs << article;
//   fs.close();
	return -1;
}

//********************
//***   RServer
//********************
// Every member as RServer() sets it: this constructor left the connection
// (_pServerStream) and the login state uninitialised, and the first
// command wrote to whatever the memory held (cChunk crashed on FreeBSD).
RServer::RServer(MPList * serverlist)
:	_ServerList(NULL), _CurrentServer(NULL), _pServerStream(NULL),
	_authenticating(0), _connecting(0), _over_unlisted(false),
	_active_incomplete(false), _active_any_complete(false), _MaxArticleSize(1024 * 1024)
{
	VERB(slog.p(Logger::Debug) << "RServer::RServer/1\n");
	init(serverlist);
}

RServer::~RServer()
{
	VERB(slog.p(Logger::Debug) << "RServer::~RServer()\n");
	setserverlist(NULL);
}

void RServer::init(MPList * serverlist)
{
	VERB(slog.p(Logger::Debug) << "RServer::init/1\n");

	_ServerList = serverlist;
	_CurrentServer = NULL;

	if (!_OverviewFormat)
		_OverviewFormat = new OverviewFmt();
	if (!_ActiveDB)
		_ActiveDB = NULL;
}

// A retry starts with a new stream: with Options ssl the old one's GnuTLS
// session had done its handshake on the old connection, and a handshake
// with it on the new one failed every time. (No stream at all: an
// unexpected positive reply closed it, see reply_unexpected.) A retry
// drops a pending 503 to MODE READER (see RSERVER_CONNECT_ALIVE); a
// reply on the connection settles it.
#define RSERVER_CONNECT_CHECK_CONNECTION(errstrg) \
    if(!_pServerStream || !_pServerStream->good()) { \
      delete _pServerStream; \
      _pServerStream = NULL; \
      stop_check(); \
      if(i) { \
	i--; \
	sleep(1); \
	continue; \
      } \
      snprintf(buf, sizeof(buf), "Connection to %s:%s failed",\
	       _CurrentServer->hostname.c_str(),\
	       _CurrentServer->servicename.c_str()); \
      throw SystemError(buf,errno, ERROR_LOCATION); \
    } \
    RSERVER_CONNECT_ALIVE()

/*
 * A 503 to MODE READER on a connection not seen closed: "not supported",
 * or old INN's "503 Timeout" with a close that comes a moment later. It is
 * settled without timing: MODE READER is turned off only once this
 * connection has shown it is alive (a reply to a later set-up command, or
 * connect() done). If a later set-up command finds the connection broken,
 * connect() retries and MODE READER stays on.
 */
#define RSERVER_CONNECT_ALIVE() \
    if(mode_reader_503) { \
      mode_reader_503 = false; \
      slog.p(Logger::Warning) << "mode reader failed, ignored\n"; \
      _CurrentServer->nntpflags &= ~MPListEntry::F_MODE_READER; \
    }

/*
 * A reply to MODE READER or LIST OVERVIEW.FMT after which the server
 * closes the connection: the connection is made again (Retries), as when
 * it broke; such a reply used to turn the command off for the rest of the
 * process. A 400 to MODE READER always counts (the server closes, RFC 3977
 * 3.2.1). A 503 (old INN's "503 Timeout"), and a 400 to the optional LIST
 * OVERVIEW.FMT, count only with the end of the stream right behind them,
 * checked at that instant as issue() does (input_pending()); otherwise a
 * 503 to MODE READER is "not supported" (turned off), and a 400 or 503 to
 * LIST OVERVIEW.FMT leaves the standard format for this connection. A
 * close that comes only later is caught by the next set-up command: after
 * a 503 to MODE READER the decision waits for it (RSERVER_CONNECT_ALIVE),
 * and after a 400 or 503 to LIST OVERVIEW.FMT a broken connection at the
 * GROUP that connect() selects again makes connect() retry. Left: a close
 * that comes only after connect() is done makes one command fail (or
 * reconnect), or turns MODE READER off for the session.
 */
static bool setup_reply_closed(const string & resp, sockstream * s,
			       bool optional)
{
	const bool r400 = NNTP_ISCODE(resp.c_str(), "400");
	if (r400 && !optional)
		return true;
	return (r400 || NNTP_ISCODE(resp.c_str(), "503")) &&
	    s->input_pending();
}

#define RSERVER_CONNECT_CHECK_CLOSED(cmd, optional) \
    if(setup_reply_closed(resp, _pServerStream, optional)) { \
      slog.p(Logger::Warning) << "news server " \
	<< _CurrentServer->hostname << " answered " cmd " with \"" \
	<< resp << "\" while connecting" \
	<< (i ? ", connecting again\n" : "\n"); \
      _pServerStream->abort(); \
    } \
    RSERVER_CONNECT_CHECK_CONNECTION("Cannot read data from %s:%s")

/*
 * MODE READER refused with a reply that doesn't say it is unsupported
 * (403, 480 without a login, 502, a rate limit; see reply_unsupported).
 * Turning it off, as before, did so for the rest of the process. Going on
 * without it on this connection would talk to a mode-switching server
 * (RFC 3977 3.4.2, 5.3) in transit mode: its GROUP fails (401), a LIST ACTIVE
 * with a pattern may get 500, which turns patterns off for good (the whole
 * list is fetched instead), and other commands get answers that are wrong
 * for a reader (an ARTICLE by message-ID refused). So this connection is
 * given up like one that couldn't be made (StreamGuard closes it), and
 * MODE READER stays on for the next one. (Logged once per process: a
 * client session, an updatenews run.)
 */
static void mode_reader_refused(const MPListEntry * server,
				const string & resp)
{
	static bool logged = false;
	if (!logged) {
		logged = true;
		slog.p(Logger::Warning) << "news server " << server->hostname
		    << ":" << server->servicename << " refused MODE READER ("
		    << resp << "), giving up the connection; logged once, "
		    "MODE READER is sent again on each new connection\n";
	}
	throw SystemError("RServer::connect: MODE READER refused", -1,
			  ERROR_LOCATION);
}

/*
 * The program stops (SIGTERM, SIGINT, see sockstream::stopping): no new
 * connection to the news server and no retry. The exception ends the
 * command; the callers' retry loops pass it on.
 */
void RServer::stop_check()
{
	if (!sockstream::stopping())
		return;
	string m("connection to news server given up: shutting down");
	if (_CurrentServer)
		m = "connection to " + _CurrentServer->hostname + ":" +
		    _CurrentServer->servicename + " given up: shutting down";
	throw SystemError(m.c_str(), -1, ERROR_LOCATION);
}

/*
 * Sets a flag for its lifetime and restores the old value, also when an
 * exception leaves the scope (connect() runs again, nested, when issue()
 * reconnects).
 */
class FlagGuard {
	int &flag;
	int old;
	bool active;
  public:
	explicit FlagGuard(int &f) : flag(f), old(f), active(true) { flag = 1; }
	void release() { if (active) { flag = old; active = false; } }
	~FlagGuard() { release(); }
};

/*
 * Deletes the stream connect() is setting up when an exception leaves it
 * before the set-up is done. issue() throws on a reply shorter than a
 * code (to MODE READER, STARTTLS or LIST OVERVIEW.FMT), and authenticate()
 * on a refused login: the stream stayed, is_connected() was true, and the
 * next command went out on it without STARTTLS or the login. A 480 to it
 * then made issue() send User and Password in plain text.
 */
class StreamGuard {
	sockstream *&stream;
	bool active;
  public:
	explicit StreamGuard(sockstream *&s) : stream(s), active(true) {}
	void release() { active = false; }
	~StreamGuard() {
		if (active && stream) {
			delete stream;
			stream = NULL;
		}
	}
};

void RServer::connect()
{
	VERB(slog.p(Logger::Debug) << "RServer::connect()\n");
	if (is_connected())
		return;
	stop_check();

	const time_t now = time(NULL);
	if (now <
	    _CurrentServer->connectFailed + _CurrentServer->connectBackoff) {
		throw SystemError("RServer::connect: no connection to news server");
	}

	string grt, resp;
	char buf[1024];
	unsigned int i = _CurrentServer->retries;
	// No login in issue() on a 480 until connect() has done STARTTLS and
	// its own login: a 480 to MODE READER (from the server, or injected
	// by anyone in the middle) used to send User and Password in plain
	// text before STARTTLS.
	FlagGuard connecting(_connecting);
	StreamGuard half_open(_pServerStream);
	int mode_reader_after_login = 0;
	// (this attempt: a 503 to MODE READER not settled yet; the
	// standard format after a 400 or 503 to LIST OVERVIEW.FMT)
	bool mode_reader_503 = false;
	bool overview_fmt_fallback = false;
#if !defined(HAVE_GNUTLS)
	// Without GnuTLS, ssl and starttls can't be honoured; connecting in
	// plain text instead would send the login unencrypted.
	if (_CurrentServer->flags &
	    (MPListEntry::F_SSL | MPListEntry::F_STARTTLS)) {
		slog.p(Logger::Error) << _CurrentServer->hostname << ":"
			<< _CurrentServer->servicename
			<< " needs TLS (Options ssl or starttls), but NewsCache was "
			   "built without GnuTLS\n";
		throw SystemError("RServer::connect: TLS not available", -1,
				  ERROR_LOCATION);
	}
#endif

	for (;;) {
		// (each attempt asks again: the last one may have broken
		// after a 480 to MODE READER)
		mode_reader_after_login = 0;
		mode_reader_503 = false;
		overview_fmt_fallback = false;
		_over_unlisted = false;
		slog.p(Logger::Debug) << "RServer::connect: Connecting to " <<
		  _CurrentServer->hostname << " to servicename " <<
		  _CurrentServer->servicename << "\n";
		_pServerStream = new sockstream(_CurrentServer->flags & MPListEntry::F_SSL);
		_pServerStream->set_tls(!(_CurrentServer->flags & MPListEntry::F_TLS_NOVERIFY),
					_CurrentServer->tlsCAFile);
		_CurrentServer->connectFailed = time(NULL);

		const struct sockaddr *bindFrom =
		  (_CurrentServer->bindFrom.ss_family == AF_UNSPEC) ?
		  NULL : (const struct sockaddr *) &_CurrentServer->bindFrom;
		// bind() wants the length of the address family: FreeBSD and
		// macOS refuse the size of a whole sockaddr_storage
		const socklen_t bindFromLen =
		  (_CurrentServer->bindFrom.ss_family == AF_INET6) ?
		  sizeof(struct sockaddr_in6) : sizeof(struct sockaddr_in);

		// a server that stops answering (or reading) ends the
		// connection after ReadTimeout instead of holding the
		// session, and the locks it holds, for good
		_pServerStream->set_io_timeout(_CurrentServer->readTimeout);
		_pServerStream->connect(_CurrentServer->hostname.c_str(),
					_CurrentServer->servicename.c_str(),
					bindFrom,
					bindFromLen,
					_CurrentServer->connectTimeout);
		if (!_pServerStream->good()) {
			delete _pServerStream;
			_pServerStream = NULL;
			stop_check();
			throw
			    SystemError
			    ("RServer::connect: cannot connect to news server",
			     errno, ERROR_LOCATION);
		}
		_pServerStream->setnodelay();
		_pServerStream->unsetf(ios::skipws);

		//FIXME! repl nlreadline by nntpreadline that transparently
		//FIXME! provides auth? use a authenticator callback class, that 
		//FIXME! supplies all the negotiation between client/server. Will
		//FIXME! get a server and a client handle as well as server and 
		//FIXME! groupname to send correct passwd to correct server/group
		//FIXME! RECONNECT/RETRY? HOW IMPLEMENT? What happens if module 
		//FIXME! cannot handle this?!?
		readstatus(grt, 0);
		// (no line when nothing came: the check below says why)
		if (_pServerStream->good())
			slog.p(Logger::Info) << grt << "\n";

		RSERVER_CONNECT_CHECK_CONNECTION
		    ("Connection to %s:%s failed");
		if (grt[0] != '2' || grt[1] != '0'
		    || (grt[2] != '0' && grt[2] != '1')) {
			string c("_connect_"), e("20[01]");
			delete _pServerStream;
			_pServerStream = NULL;
			throw ResponseError(c, e, grt);
		}

		if (_CurrentServer->nntpflags & MPListEntry::F_MODE_READER) {
			// mode reader
			resp = issue("mode reader\r\n", NULL);
			RSERVER_CONNECT_CHECK_CLOSED("MODE READER", false);
			if (NNTP_ISCODE(resp.c_str(), "480")
			    && _CurrentServer->user[0]) {
				// the server wants the login first: again
				// after STARTTLS and the login
				mode_reader_after_login = 1;
			} else if (NNTP_ISCODE(resp.c_str(), "483")
				   && (_CurrentServer->flags &
				       MPListEntry::F_STARTTLS)) {
				// The server wants TLS first (483, RFC 3977
				// 3.2.1). MODE READER isn't sent again after
				// STARTTLS: "The client MUST NOT issue MODE
				// READER more than once in a session or after
				// any security or privacy commands are issued"
				// (RFC 3977 5.3.2). This connection goes on
				// without it, STARTTLS follows; MODE READER
				// stays on, and the next connection sends it
				// again. Without Options starttls a 483 is a
				// refusal below (never plain text instead).
				// (Logged once per process.)
				static bool mode_reader_483_logged = false;
				if (!mode_reader_483_logged) {
					mode_reader_483_logged = true;
					slog.p(Logger::Warning) << "news server "
					    << _CurrentServer->hostname
					    << " wants TLS before MODE READER ("
					    << resp << "), going on without it on "
					       "the connection; logged once, MODE "
					       "READER is sent again on each new "
					       "connection\n";
				}
			} else if (resp[0] == '2' && resp[1] == '0'
			    && (resp[2] == '0' || resp[2] == '1')) {
				grt = resp;
			} else if (NNTP_ISCODE(resp.c_str(), "503")) {
				// settled by the next reply on this
				// connection, see RSERVER_CONNECT_ALIVE
				mode_reader_503 = true;
			} else if (reply_unsupported(resp)) {
				// (500, 501, or a positive reply other than
				// 200 or 201: the server doesn't know it.
				// A positive one may come with a block that
				// would be read as the next reply: that
				// closes the connection, and a new one is
				// made without MODE READER.)
				reply_unexpected(resp);
				slog.
				    p(Logger::
				      Warning) <<
				    "mode reader failed, ignored\n";
				_CurrentServer->nntpflags &=
				    ~MPListEntry::F_MODE_READER;
				RSERVER_CONNECT_CHECK_CONNECTION
				    ("Cannot read data from %s:%s");
			} else {
				mode_reader_refused(_CurrentServer, resp);
			}
		}

#if defined(HAVE_GNUTLS)
		if (_CurrentServer->flags & MPListEntry::F_STARTTLS) {
			// STARTTLS is required: if it is refused or the TLS
			// handshake fails, give up instead of continuing (and
			// sending User/Password) in plain text, which anyone
			// in the middle could force by rejecting STARTTLS.
			resp = issue("starttls\r\n", NULL);
			RSERVER_CONNECT_CHECK_CONNECTION
			    ("Cannot read data from %s:%s");
			if (resp[0] != '3' || resp[1] != '8' || resp[2] != '2') {
				slog.p(Logger::Error) << "STARTTLS refused by "
					<< _CurrentServer->hostname << ":"
					<< _CurrentServer->servicename << ": " << resp
					<< "; not continuing without TLS\n";
				string c("_starttls_"), e("382");
				delete _pServerStream;
				_pServerStream = NULL;
				throw ResponseError(c, e, resp);
			}
			sockstream *sslStream = _pServerStream->starttls(
				_CurrentServer->hostname.c_str(), _CurrentServer->connectTimeout);
			if (!sslStream || !sslStream->connected()) {
				delete sslStream;
				delete _pServerStream;
				_pServerStream = NULL;
				throw SystemError("RServer::connect: STARTTLS handshake failed",
						  -1, ERROR_LOCATION);
			}
			delete _pServerStream;
			_pServerStream = sslStream;
			_pServerStream->unsetf(ios::skipws);
		}
#endif

		bool logged_in = false;
		if (_CurrentServer->user[0]) {
			authenticate();
			RSERVER_CONNECT_CHECK_CONNECTION
			    ("Cannot read data from %s:%s");
			logged_in = true;
		}

		if (mode_reader_after_login) {
			resp = issue("mode reader\r\n", NULL);
			RSERVER_CONNECT_CHECK_CLOSED("MODE READER", false);
			if (resp[0] == '2' && resp[1] == '0'
			    && (resp[2] == '0' || resp[2] == '1')) {
				grt = resp;
			} else if (NNTP_ISCODE(resp.c_str(), "503")) {
				mode_reader_503 = true;
			} else if (reply_unsupported(resp)) {
				// (a positive reply closes the connection,
				// as above)
				reply_unexpected(resp);
				slog.p(Logger::Warning)
				    << "mode reader failed, ignored\n";
				_CurrentServer->nntpflags &=
				    ~MPListEntry::F_MODE_READER;
				RSERVER_CONNECT_CHECK_CONNECTION
				    ("Cannot read data from %s:%s");
			} else {
				// (a 480 again after the login, too)
				mode_reader_refused(_CurrentServer, resp);
			}
		}
		// After a login the greeting's 200/201 (and MODE READER's,
		// when it came before the login) may be out of date: the
		// account may post where the host may not, or the other way
		// round. CAPABILITIES lists POST when posting is allowed now
		// (RFC 3977 5.2, 6.3.1); a server without it keeps the greeting's
		// word. (The groups of a server that grants posting at login
		// were all stored read-only, with setpostflag.)
		if (logged_in) {
			resp = issue("capabilities\r\n", NULL);
			RSERVER_CONNECT_CHECK_CLOSED("CAPABILITIES", true);
			if (NNTP_ISCODE(resp.c_str(), "101")) {
				bool post = false, over = false;
				ReplyBudget budget(OVERVIEW_FMT_ROWS, OVERVIEW_FMT_BYTES,
						   OVERVIEW_FMT_SECONDS);
				try {
					ReplyReadGuard reply(*_pServerStream, OVERVIEW_FMT_SECONDS);
					string line;
					for (;;) {
						size_t wire_bytes = 0;
						nlreadline(*_pServerStream, line, 1,
							   NNTP_MAXLINE, &wire_bytes);
						if (budget.expired())
							throw ReplyLimitError(budget);
						if (!_pServerStream->good() &&
						    _pServerStream->reply_expired())
							throw ReplyLimitError(budget, true);
						// (cut off: the check below connects
						// again, as for LIST OVERVIEW.FMT)
						if (!_pServerStream->good())
							break;
						if (line == ".\r\n") {
							if (!budget.finish(wire_bytes))
								throw ReplyLimitError(budget);
							break;
						}
						if (!budget.add(wire_bytes))
							throw ReplyLimitError(budget);
						if (strncasecmp(line.c_str(), "POST", 4) == 0 &&
						    strchr(" \t\r\n", line[4]))
							post = true;
						if (strncasecmp(line.c_str(), "OVER", 4) == 0 &&
						    strchr(" \t\r\n", line[4]))
							over = true;
					}
					reply.finish();
				} catch(const ReplyLimitError &e) {
					slog.p(Logger::Error) << _CurrentServer->hostname
					    << ": CAPABILITIES: " << e._errtext << "\n";
					reply_unread();
					throw;
				} catch(...) {
					reply_unread();
					throw;
				}
				RSERVER_CONNECT_CHECK_CONNECTION
				    ("Cannot read data from %s:%s");
				grt = post ? "200" : "201";
				_over_unlisted = !over;	// (XOVER, see overview())
			} else if (resp[0] >= '1' && resp[0] <= '3') {
				// (another positive reply may come with a
				// block: that closes the connection, as for
				// MODE READER)
				reply_unexpected(resp);
				RSERVER_CONNECT_CHECK_CONNECTION
				    ("Cannot read data from %s:%s");
			}
		}
		// (per connection: CAPABILITIES may say otherwise on the
		// next one, and posting isn't an option of the server's entry)
		if (grt[2] == '1') {
			_CurrentServer->nntpflags &= ~MPListEntry::F_POST;
		} else {
			_CurrentServer->nntpflags |= MPListEntry::F_POST;
		}

		// COMPRESS DEFLATE (RFC 8054) last of the set-up commands
		// that change the session: no STARTTLS, AUTHINFO or MODE
		// READER may follow it. A server that refuses it, or doesn't
		// know it, is used without compression.
		if (_CurrentServer->flags & MPListEntry::F_COMPRESS) {
#if defined(HAVE_ZLIB)
			// (the algorithm's name is case-sensitive: RFC 8054 5.3)
			resp = issue("COMPRESS DEFLATE\r\n", NULL);
			RSERVER_CONNECT_CHECK_CONNECTION
			    ("Cannot read data from %s:%s");
			if (NNTP_ISCODE(resp.c_str(), "206")) {
				if (!_pServerStream->start_compress()) {
					// the server compresses from here
					// on: the connection can't be used
					delete _pServerStream;
					_pServerStream = NULL;
					throw SystemError("RServer::connect: "
					    "cannot start compression", -1,
					    ERROR_LOCATION);
				}
				slog.p(Logger::Info) << "compression active with "
				    << _CurrentServer->hostname << "\n";
			} else {
				slog.p(Logger::Notice) << "news server "
				    << _CurrentServer->hostname << ":"
				    << _CurrentServer->servicename
				    << " refused COMPRESS DEFLATE: " << resp
				    << "; not compressing\n";
			}
#else
			slog.p(Logger::Warning) << _CurrentServer->hostname
			    << ":" << _CurrentServer->servicename
			    << ": Options compress needs a build with zlib; "
			       "not compressing\n";
#endif
		}

		if (_CurrentServer->
		    nntpflags & MPListEntry::F_LIST_OVERVIEW_FMT) {
			// (no expected code: issue() threw on any other reply,
			// so the fallback below never ran and connect() was
			// left half done; the list is read only after a 215)
			resp = issue("list overview.fmt\r\n", NULL);
			RSERVER_CONNECT_CHECK_CLOSED("LIST OVERVIEW.FMT", true);
			if (resp[0] == '2' && resp[1] == '1' && resp[2] == '5') {
				// (the whole reply within a time and size limit,
				// else the connection is closed as for a cut-off
				// list; a slow or endless list held connect())
				ReplyBudget budget(OVERVIEW_FMT_ROWS, OVERVIEW_FMT_BYTES,
						   OVERVIEW_FMT_SECONDS);
				try {
					ReplyReadGuard reply(*_pServerStream, OVERVIEW_FMT_SECONDS);
					_OverviewFormat->readxoin(*_pServerStream, &budget);
					reply.finish();
				} catch(const ReplyLimitError &e) {
					slog.p(Logger::Error) << _CurrentServer->hostname
					    << ": LIST OVERVIEW.FMT: " << e._errtext << "\n";
					reply_unread();
					throw;
				} catch(...) {
					reply_unread();
					throw;
				}
				// (a list cut off, or a line too long: else
				// the next command reconnected, nested)
				RSERVER_CONNECT_CHECK_CONNECTION
				    ("Cannot read data from %s:%s");
			} else if (NNTP_ISCODE(resp.c_str(), "500") ||
				   NNTP_ISCODE(resp.c_str(), "501") ||
				   (resp[0] >= '1' && resp[0] <= '3')) {
				// (500, 501, or a positive reply other than
				// 215: the server doesn't know it. A positive
				// one may come with a block: that closes the
				// connection, as for MODE READER.)
				reply_unexpected(resp);
				slog.
				    p(Logger::
				      Warning) <<
				    "list overview.fmt failed, ignored\n";
				_CurrentServer->nntpflags &=
				    ~MPListEntry::F_LIST_OVERVIEW_FMT;
				RSERVER_CONNECT_CHECK_CONNECTION
				    ("Cannot read data from %s:%s");
				goto rserver__connect_no_list_overview_fmt;
			} else {
				// Any other reply (403, 480, 502, a rate
				// limit; 400 and 503 on a connection that
				// stays open too, LIST OVERVIEW.FMT is
				// optional): the standard format (RFC 3977
				// 8.4) for this connection; the next one asks
				// again. Turning it off did so for the rest of
				// the process. (Logged once per process.)
				if (NNTP_ISCODE(resp.c_str(), "400") ||
				    NNTP_ISCODE(resp.c_str(), "503"))
					overview_fmt_fallback = true;
				static bool overview_fmt_refused_logged = false;
				if (!overview_fmt_refused_logged) {
					overview_fmt_refused_logged = true;
					slog.p(Logger::Warning) << "news server "
					    << _CurrentServer->hostname
					    << " refused LIST OVERVIEW.FMT (" << resp
					    << "), standard overview format for the "
					       "connection; logged once, asked again "
					       "on each new connection\n";
				}
				goto rserver__connect_no_list_overview_fmt;
			}
		} else {
		      rserver__connect_no_list_overview_fmt:
#ifdef HAVE_SSTREAM
			istringstream standardOverviewFmt
#else
			istrstream standardOverviewFmt
#endif
			    ("Subject:\nFrom:\nDate:\nMessage-ID:\nReferences:\nBytes:\nLines:\n");
			_OverviewFormat->readxoin(standardOverviewFmt);
		}

		// The current group is selected again as part of the set-up,
		// with both guards still on. Selected after the guards were
		// released, a 400 or a closed connection at this GROUP made
		// issue() reconnect from inside connect(), whose GROUP
		// reconnected again, nested without limit until the stack
		// overflowed. Now such a GROUP fails this connect() like a
		// failed connection (the stream goes): the caller's issue()
		// tries again, up to Retries times.
		if (_CurrentGroup.name()[0] != '\0') {
			try {
				selectgroup(_CurrentGroup.name(), 1);
			}
			catch(NoSuchGroupError &) {
				// The group is gone; the connection is fine, with
				// no group selected. Thrown, this 411 failed the
				// command that reconnected, also one that has
				// nothing to do with the group: 411 to GROUP of
				// another one, 441 to a POST that was never sent.
				// A command that needs the group gets 412.
				_CurrentGroup.init();
			}
			catch(ResponseError & re) {
				// The connection broke at this GROUP right after
				// a 400 or 503 to LIST OVERVIEW.FMT, or a 503 to
				// MODE READER: the server closed after that
				// reply. The connection is made again here
				// (Retries); this used to fail the command.
				if ((overview_fmt_fallback || mode_reader_503) &&
				    (!_pServerStream || !_pServerStream->good())) {
					RSERVER_CONNECT_CHECK_CONNECTION
					    ("Cannot read data from %s:%s");
				}
				slog.p(Logger::Warning) << "news server "
				    << _CurrentServer->hostname
				    << ": GROUP failed after reconnecting: "
				    << re._got << "\n";
				throw SystemError("RServer::connect: GROUP failed "
						  "after reconnecting", -1,
						  ERROR_LOCATION);
			}
		}
		RSERVER_CONNECT_ALIVE();
		// set up: from here a 480 may be answered with a new login
		half_open.release();
		connecting.release();
		_CurrentServer->connectFailed = 0;
		return;
	}
}

#undef RSERVER_CONNECT_CHECK_CLOSED
#undef RSERVER_CONNECT_CHECK_CONNECTION
#undef RSERVER_CONNECT_ALIVE

void RServer::disconnect()
{
	VERB(slog.p(Logger::Debug) << "RServer::disconnect()\n");
	if (_pServerStream != NULL) {
		*_pServerStream << "quit\r\n";
		// Who is interested in this return code? 
		delete _pServerStream;
		_pServerStream = NULL;
	}
}

// Invalid compressed data from the server ends the input as if the
// connection had been closed (RFC 8054 2.2.2): this says why.
void RServer::log_compress_error()
{
	const char *err;

	if (_pServerStream && _CurrentServer &&
	    (err = _pServerStream->compress_error()) != NULL)
		slog.p(Logger::Error) << "news server "
		    << _CurrentServer->hostname << ": compressed data: "
		    << err << "\n";
}

/*
 * An exception left the rest of a multi-line reply (an article, an
 * overview, the active list) unread, e.g. a CorruptDBError of the spool
 * while storing it: the next command would read that rest as its reply,
 * and every command after it too. The connection is closed instead.
 */
void RServer::reply_unread()
{
	log_compress_error();
	if (_CurrentServer)
		slog.p(Logger::Warning) << "error while reading a reply of "
		    << "news server " << _CurrentServer->hostname
		    << ", closing the connection\n";
	if (_pServerStream) {
		_pServerStream->abort();
		delete _pServerStream;
		_pServerStream = NULL;
	}
}

/*
 * NewsCache sends one command at a time and reads its reply to the end,
 * so nothing is left in the buffer when the next command goes out. Bytes
 * that are there came with an earlier reply: a block after a status that
 * didn't announce one (215 and a list in reply to GROUP, 430 and text),
 * the rest of a line longer than NNTP_MAXLINE. Read as the reply to the
 * next command they put it and every later one out of step (an article
 * the server has came back as 430). The connection is closed instead,
 * and a new one is made; in connect() the set-up fails, and the caller
 * tries again.
 */
void RServer::stale_reply()
{
	slog.p(Logger::Warning) << "news server " << _CurrentServer->hostname
	    << " sent more than its reply, closing the connection\n";
	_pServerStream->abort();
	delete _pServerStream;
	_pServerStream = NULL;
	if (_connecting)
		throw SystemError("news server sent more than its reply", -1,
				  ERROR_LOCATION);
	connect();
}

/*
 * A positive reply (1xx, 2xx, 3xx) that the command didn't expect may
 * come with a block, and only the replies a command expects tell where
 * theirs ends (RFC 3977 3.1): a 215 and a list in reply to GROUP, a 222
 * and a body in reply to ARTICLE. The rest of such a block that arrives
 * after the next command was sent isn't in the buffer yet, so
 * stale_reply() can't see it, and it is read as that command's reply. The
 * connection is closed instead; the next command makes a new one. A 4xx
 * or 5xx reply is one line (RFC 3977 3.1) and keeps the connection.
 */
bool RServer::reply_unexpected(const string & resp)
{
	if (resp.empty() || resp[0] < '1' || resp[0] > '3')
		return false;
	if (_CurrentServer)
		slog.p(Logger::Warning) << "news server "
		    << _CurrentServer->hostname << " answered "
		    << resp.substr(0, 3) << ", not a reply to the command; "
		    "closing the connection\n";
	if (_pServerStream) {
		_pServerStream->abort();
		delete _pServerStream;
		_pServerStream = NULL;
	}
	return true;
}

/*
 * Reads a status line: the greeting, the reply to a command, POST's 240.
 * ReadTimeout limits each wait for data, not the line, so a server that
 * sent a byte just before each ReadTimeout ran out kept one line going for
 * up to NNTP_MAXLINE times ReadTimeout (days), and the session waited, with
 * the locks its caller holds (on a first fill of the active list the
 * refresh lock, which other sessions then wait for). The whole line has
 * ReadTimeout + STATUS_LINE_SECONDS now (each wait still at most
 * ReadTimeout). Past that the connection is aborted (no QUIT, no flush to
 * a peer that isn't answering) and the stream is bad, as when the server
 * closed it, so the callers retry (Retries) or fail as for a lost
 * connection. The part of the line that came is dropped (and issue() in
 * connect() hands on nothing from a bad stream): a cut "211 n f l" from the
 * GROUP of the set-up was taken for the group's numbers.
 * ReadTimeout 0 stays "no timeout at all".
 */
int RServer::readstatus(string & line, int keepnl)
{
	const unsigned int seconds =
	    status_line_seconds(_CurrentServer->readTimeout);
	if (!seconds)
		return nlreadline(*_pServerStream, line, keepnl, NNTP_MAXLINE);

	if (!_pServerStream->begin_reply(seconds)) {
		// (a connection already closed; or the socket's flags can't
		// be changed: then it can't be read with a deadline, and is
		// given up like a lost one)
		_pServerStream->abort();
		line.clear();
		return 0;
	}
	int rs;
	try {
		rs = nlreadline(*_pServerStream, line, keepnl, NNTP_MAXLINE);
	}
	catch(...) {
		_pServerStream->end_reply();
		throw;
	}
	const bool expired = !_pServerStream->good() &&
	    _pServerStream->reply_expired();
	// (closes the connection itself when the socket can't be made
	// blocking again)
	_pServerStream->end_reply();
	if (expired) {
		slog.p(Logger::Error) << "news server "
		    << _CurrentServer->hostname
		    << " took too long to send a status line ("
		    << seconds << " s), closing the connection\n";
		_pServerStream->abort();
		line.clear();
		return 0;
	}
	return rs;
}

/*
 * Reads the text of an article (after a 220) into art. When the server
 * closed the connection before the "." line, the article is cut off: the
 * connection is closed and SystemError thrown, so that it isn't served or
 * stored as if it were complete (readtext stops at the end of the input
 * without telling). The same for an article larger than MaxArticleSize.
 */
void RServer::readarticle(Article * art)
{
	int r;
	bool expired = false;

	// the whole article within a time that grows with MaxArticleSize: a
	// server that sends a byte per ReadTimeout would hold the session, and
	// the locks its caller holds, for ever
	try {
		ReplyReadGuard reply(*_pServerStream,
				     article_reply_seconds(_MaxArticleSize));
		r = art->read(*_pServerStream, _MaxArticleSize);
		expired = !_pServerStream->good() && _pServerStream->reply_expired();
		reply.finish();
	}
	catch(...) {
		reply_unread();
		throw;
	}
	if (expired) {
		slog.p(Logger::Error) << "news server "
		    << _CurrentServer->hostname
		    << " took too long to send an article, closing the connection\n";
		_pServerStream->abort();
		delete _pServerStream;
		_pServerStream = NULL;
		throw SystemError("article reply deadline exceeded", -1,
				  ERROR_LOCATION);
	}
	if (r < 0) {
		// the rest of it is unread: the connection is out of step
		slog.p(Logger::Warning) << "news server "
		    << _CurrentServer->hostname
		    << " sent an article larger than MaxArticleSize ("
		    << _MaxArticleSize << " bytes), closing the connection\n";
		disconnect();
		throw ArticleTooLargeError(ERROR_LOCATION);
	}
	if (!_pServerStream->good()) {
		// (or the program stops: then it isn't the server's doing)
		if (!sockstream::stopping())
			slog.p(Logger::Warning) << "news server "
			    << _CurrentServer->hostname
			    << " closed the connection in the middle of an article\n";
		disconnect();
		throw SystemError(sockstream::stopping() ?
				  "article not read to its end: shutting down" :
				  "article cut off by the news server", -1,
				  ERROR_LOCATION);
	}
}

void RServer::authenticate()
{
	string cmd, resp;

	_authenticating = 1;
	try {
		// std::string: a fixed buffer cut long values off with their
		// CRLF, and the server waited for the end of the line.
		cmd = "authinfo user " + _CurrentServer->user + "\r\n";
		resp = issue(cmd.c_str(), NULL);
		if (resp[0] == '3') {
			cmd = "authinfo pass " + _CurrentServer->passwd + "\r\n";
			resp = issue(cmd.c_str(), NULL);
		}
	}
	catch(...) {
		_authenticating = 0;
		throw;
	}
	_authenticating = 0;
	// The connection broke while connect() set it up: no reply, no
	// refusal; connect() sees the bad stream and connects again.
	if (_connecting && !_pServerStream->good())
		return;
	if (resp[0] != '2') {
		string c("_authenticate_"), e("[23]..");
		delete _pServerStream;
		_pServerStream = NULL;
		throw ResponseError(c, e, resp);
	}
}

// The command as it may be logged or put in an error: AUTHINFO without
// its arguments (the user name and password of the news server), like
// the client's AUTHINFO in the session log.
static string loggable(const char *command)
{
	if (strncasecmp(command, "authinfo", 8) == 0)
		return "authinfo (arguments not shown)";
	string c(command);
	while (!c.empty() && (c[c.size() - 1] == '\n' || c[c.size() - 1] == '\r'))
		c.erase(c.size() - 1);
	return c;
}

string RServer::issue(const char *command, const char *expresp)
{
	string req, resp;
	int rs;
	int i = _CurrentServer->retries + 1;
	int relogin = 0;
	// OVER and LISTGROUP can be done without (XOVER, the overview). Some
	// servers answer a command they don't know with 400 and go on. Taken
	// for a close each time, OVER was sent until the retries ran out, and
	// XOVER never. A 400 to it on a new connection too (or with no
	// retry left) is its reply, if the server doesn't close behind it.
	bool closed400 = false;
	const bool optional = strncasecmp(command, "over ", 5) == 0 ||
	    strncasecmp(command, "listgroup ", 10) == 0;
	// An AUTHINFO of a login again in the middle of a session (a 480):
	// a new connection logs in itself (connect), so after one this
	// command is done, not sent again (see below).
	const bool session_login = _authenticating && !_connecting;

	req = "issue " + loggable(command) + "\n";
	slog.p(Logger::Info) << "RServer::issue: " << req.c_str();
	if (!is_connected())
		connect();
	else if (_pServerStream->rdbuf()->in_avail() > 0)
		stale_reply();
	// Send command
	for (;;) {
		try {
			*_pServerStream << command << flush;
		}
		catch(...) {
			slog.
			    p(Logger::
			      Error) <<
			    "RServer::issue: error in command sending, good: "
			    << _pServerStream->good() << "\n";
		}
		// 0 if nlreadline throws: no response, so the check after the
		// loop throws ResponseError.
		rs = 0;
		try {
			rs = readstatus(resp, 0);
		}
		catch(...) {
			slog.
			    p(Logger::
			      Error) <<
			    "RServer::issue: error in command readline\n";
		}
		// If the remote server closed the connection (400), reconnect,
		// but not while connect() itself sets the connection up: its
		// commands get the reply as it is (connect() checks them), or a
		// 400/503 to MODE READER or LIST OVERVIEW.FMT reconnected, which
		// sent them again, recursing until the stack overflowed (with a
		// new upstream connection each time).
		if (!_pServerStream->good()) {
			stop_check();
			log_compress_error();
		}
		if (_connecting) {
			if (!_pServerStream->good()) {
				// The connection broke (closed, ReadTimeout, the
				// status line's deadline): there is no reply, and a
				// part of a line that came before is none either.
				// connect() sees the bad stream and connects again
				// (Retries). The ResponseError thrown below for a
				// missing reply skipped that, and the command
				// failed on one dropped set-up; a cut "211 n f l"
				// was taken as the set-up GROUP's numbers.
				slog.p(Logger::Warning) << "RServer::issue: no "
				    "connection to news server while connecting\n";
				return string();
			}
			break;
		} else if (!_pServerStream->good()) {
			slog.
			    p(Logger::
			      Warning) <<
			    "RServer::issue: no connection to news server\n";
		} else if ((closed400 || i == 1) && optional &&
			   strncmp(resp.c_str(), "400", 3) == 0 &&
			   !_pServerStream->input_pending()) {
			break;
		} else if (strncmp(resp.c_str(), "400", 3) == 0
			   || (strncmp(resp.c_str(), "503", 3) == 0
			       && _pServerStream->input_pending())) {
			// 400: the server closes the connection. 503 is "not
			// supported" in RFC 3977, a reply like any other (it
			// was taken for a close, and the command sent again
			// up to Retries times); but old INN sent "503 Timeout"
			// when it closed an idle connection, which the next
			// command reads: that one has the end of the stream
			// right behind it.
			closed400 = resp[0] == '4';
			slog.
			    p(Logger::
			      Warning) <<
			    "RServer::issue: server closed connection---reconnecting\n";
		} else if (NNTP_ISCODE(resp.c_str(), "480") && !relogin
			   && !_authenticating && !_connecting
			   && _CurrentServer->user[0]) {
			// The server asks for the login again in the middle
			// of a session (a login that timed out): log in and
			// send the command once more.
			relogin = 1;
			slog.p(Logger::Notice) << "news server "
			    << _CurrentServer->hostname
			    << " asks for the login again\n";
			if (!_pServerStream->compressing()) {
				authenticate();
				continue;
			}
			// No AUTHINFO after COMPRESS (RFC 8054 2.2.2): a
			// new connection logs in before it compresses.
			slog.p(Logger::Notice) << "no login on a compressed "
			    "connection: reconnecting\n";
		} else {
			break;
		}

		// If we have lost the connection to the news server, we try
		// to reconnect to the server and reissue the command.
		for (;;) {
			i--;
			if (i == 0) {
				// The broken connection goes: with Retries 0 it
				// stayed, is_connected() was true, and every later
				// command of the session was sent on it and failed
				// without a new connection.
				disconnect();
				throw
				    SystemError
				    ("maximum number of retries reached",
				     -1, ERROR_LOCATION);
			}
			disconnect();
			try {
				connect();
				break;
			}
			catch(SystemError & se) {
				if (sockstream::stopping())
					throw;
			}
		}
		// The connection broke during a login again (a 480): the new
		// one logged in when it was made. Sent again there, the
		// AUTHINFO got 502 from a server that allows one login (as
		// NewsCache does), and the command that asked for the login
		// failed although the new connection was fine.
		if (session_login)
			return "281 logged in on a new connection";
	}

	// Check the response code
	if ((rs < 3)
	    || (expresp
		&& strncmp(expresp, resp.data(), strlen(expresp)))) {
		string c(loggable(command)), e(expresp ? expresp : "");
		if (rs >= 3)
			reply_unexpected(resp);
		throw ResponseError(c, e, resp);
	}

	return resp;
}


void RServer::setserver(MPListEntry * server)
{
	VERB(slog.p(Logger::Debug) << "RServer::setserver({"
	     << server->hostname << "," << server->servicename << "})\n");

	if (_CurrentServer == server)
		return;

	if (_CurrentServer)
		disconnect();
	_CurrentGroup.init();
	_CurrentServer = server;
}

// Reads the next number of a "211 count first last group" reply.
static int next_artnum(const char **p, artnum_t *n)
{
	while (**p == ' ' || **p == '\t')
		(*p)++;
	return parse_artnum(*p, n, p);
}

void RServer::selectgroup(const char *name, int force)
{
	VERB(slog.
	     p(Logger::Debug) << "RServer::selectgroup(" << name << ")\n");
	ASSERT(if (strlen(name) > 512) {
	       throw
	       AssertionError
	       ("RServer::selectgroup: name of newsgroup too long\n",
		ERROR_LOCATION);}
	);

	if (!force && strcmp(_CurrentGroup.name(), name) == 0)
		return;

	char buf[MAXPATHLEN];
	const char *p;
	artnum_t nbr, fst, lst;
	MPListEntry *mpe;
	string resp;

	// Find the server responsible for this newsgroup
	if ((mpe = _ServerList->server(name)) == NULL) {
		throw NoSuchGroupError("no such group", ERROR_LOCATION);
	}

	setserver(mpe);
	snprintf(buf, sizeof(buf), "group %s\r\n", name);
	// (the numbers are stored as of this time, see keep_newer below)
	nvtime_t asked = nvtime(NULL);
	resp = issue(buf, NULL);

	p = resp.c_str();
	if (!NNTP_ISCODE(p, "211")) {
		if (NNTP_ISCODE(p, "411"))
			throw NoSuchGroupError("no such group",
					       ERROR_LOCATION);
		string c(buf), e("211");
		reply_unexpected(resp);
		throw ResponseError(c, e, resp);
	}

	p += 3;
	// (This compared the end pointer with the reply string, which is
	// never equal, so a reply without numbers gave 0 0 0.)
	if (!next_artnum(&p, &nbr) || !next_artnum(&p, &fst) ||
	    !next_artnum(&p, &lst)) {
		//THROW!?! _Response_should_be_
		// 211 $n $f $l $g selected
		// $n Nbr. of articles in group
		// $f Nbr. of first article
		// $l Nbr. of last article
		// $g Name of newsgroup
		slog.p(Logger::Error)
		    <<
		    "response from news server not in >>211 n f l g ...<< format\n";
		// If we cannot parse the response code, use the first/last number 
		// and number of articles from the active database
		if (_ActiveDB->get(name, &_CurrentGroup) < 0) {
			// If the above call fails, _ActiveDB will be updated with a
			// probably inconsistent posting flag ('y')
			_CurrentGroup.set(name, 0, 0, 0);
			_ActiveDB->set(_CurrentGroup);
		}
	} else {
		if (mpe->limitgroupsize) {
			if (lst >= fst &&
			    lst - fst + 1 > mpe->limitgroupsize) {
				fst = lst - mpe->limitgroupsize + 1;
				nbr = mpe->limitgroupsize;
			}
		}

		// The reply has the numbers; the posting flag stays as the
		// active list gave it (a group not in the list gets 'y'). The
		// record is read and written under one lock: reading it first
		// with get() put back a stale flag over a list refresh, and
		// the flag was set to 'y' anyway. Numbers another session
		// asked for later (and stored first) stay, and are the ones
		// returned: the last number doesn't go back.
		_CurrentGroup.set(name, fst, lst, nbr);
		_CurrentGroup.setmtime(asked);
		_ActiveDB->set(_CurrentGroup,
			       ActiveDB::keep_flag | ActiveDB::keep_newer);
	}
}

void RServer::setserverlist(MPList * serverlist)
{
	VERB(slog.p(Logger::Debug) << "RServer::setserverlist()\n");
	// Disconnect
	disconnect();

	// Clean up
	_CurrentGroup.init();
	if (_ActiveDB) {
		delete _ActiveDB;
		_ActiveDB = NULL;
	}
	_CurrentServer = NULL;
	_ServerList = serverlist;
}

/*
 * The active list lines of the groups routed to server servernbr, as
 * GROUP is (MPList::server): the replies to "LIST ACTIVE" and to "LIST
 * ACTIVE <one Read pattern>" hold groups routed elsewhere. (A pattern
 * filter made from the Read patterns lost the place after a partial
 * match, read an excluded pattern of another server as a literal "!",
 * and couldn't give a group read by two servers alike to the first.)
 */
class RoutedFilter:public ActiveFilter {
	const MPList & _list;
	int _servernbr;
  public:
	RoutedFilter(const MPList & list, unsigned int servernbr)
	:_list(list), _servernbr((int) servernbr) {}
	bool keep(const char *line) const {
		return _list.route(line) == _servernbr;
	}
};

ActiveDB *RServer::active(bool)
{
	VERB(slog.p(Logger::Debug) << "RServer::active()\n");
	unsigned int i, flags;
	// std::string: a Read element of the config has no length limit
	// (it overflowed a 513-byte buffer)
	string cgroup, cmd;
	char c;
	bool any_complete = false;
	_active_incomplete = false;

	ASSERT(if (!_ServerList) {
	       throw
	       AssertionError
	       ("RServer::active: _ServerList is a null-pointer",
		ERROR_LOCATION);}
	);

	for (i = 0; i < _ServerList->entries.size(); i++) {
		if (!_ServerList->entries[i].hostname[0])
			continue;
		RoutedFilter routed(*_ServerList, i);
		// Connect to ith news server
		try {
			setserver(&(_ServerList->entries[i]));
			if (_CurrentServer->
			    flags & (MPListEntry::F_OFFLINE | MPListEntry::
				     F_SEMIOFFLINE))
				continue;

			connect();
			// After connect(): it sets F_POST from the greeting,
			// the MODE READER reply or, after a login,
			// CAPABILITIES. Decided before it, a
			// fresh process (updatenews -a, a session's first
			// list) stored the list's 'y' for a read-only server.
			flags =
			    ((_CurrentServer->
			      nntpflags & MPListEntry::F_POST)
			     || !(_CurrentServer->
				  flags & MPListEntry::
				  F_SETPOSTFLAG)) ? 0 : ActiveDB::
			    F_STORE_READONLY;
			flags |= ActiveDB::F_DEFER_MTIME;
			if (_CurrentServer->
			    nntpflags & MPListEntry::
			    F_LIST_ACTIVE_WILDMAT) {
				try {
					std::string::const_iterator sp =
					  _CurrentServer->read.begin();
					const std::string::const_iterator end =
					  _CurrentServer->read.end();
					do {
						// Extract a newsgroup-expression
						cgroup.clear();
						while (sp != end &&
						       (c = *sp++) != ',')
							cgroup += c;
						cmd = "list active " + cgroup +
						    "\r\n";
						nvtime_t asked = nvtime(NULL);
						issue(cmd.c_str(), "215");
						// read active database and filter unwanted groups
						try {
							ReplyReadGuard reply(*_pServerStream, ACTIVE_REPLY_SECONDS);
							_ActiveDB->
							    read(*_pServerStream,
								 &routed,
								 flags,
								 _CurrentServer->limitgroupsize,
								 asked);
							reply.finish();
						}
						catch(const ReplyLimitError &e) {
							slog.p(Logger::Error) << _CurrentServer->hostname
							    << ": LIST ACTIVE: " << e._errtext << "\n";
							reply_unread();
							throw;
						}
						catch(...) {
							reply_unread();
							throw;
						}
					} while (sp != end);
					// Complete only once every pattern's list
					// was read: a server that answered one
					// pattern and refused the next gave no whole
					// list (an empty first answer made LIST
					// ACTIVE an empty 215 again).
					any_complete = true;
				}
				catch(ResponseError & re) {
					slog.p(Logger::Notice)
					    <<
					    "list active [wildmat] failed for "
					    << _ServerList->entries[i].
					    hostname << ":" <<
					    _ServerList->entries[i].
					    servicename << "\n";
					_CurrentServer->nntpflags &=
					    ~MPListEntry::
					    F_LIST_ACTIVE_WILDMAT;
				}
			}
			if (!
			    (_CurrentServer->
			     nntpflags & MPListEntry::
			     F_LIST_ACTIVE_WILDMAT)) {
				nvtime_t asked = nvtime(NULL);
				issue("list active\r\n", "215");
				try {
					ReplyReadGuard reply(*_pServerStream, ACTIVE_REPLY_SECONDS);
					_ActiveDB->read(*_pServerStream,
							&routed,
							flags,
							_CurrentServer->limitgroupsize,
							asked);
					reply.finish();
					any_complete = true;
				}
				catch(const ReplyLimitError &e) {
					slog.p(Logger::Error) << _CurrentServer->hostname
					    << ": LIST ACTIVE: " << e._errtext << "\n";
					reply_unread();
					throw;
				}
				catch(...) {
					reply_unread();
					throw;
				}
				if (!_pServerStream->good()) {
					disconnect();
					throw SystemError(sockstream::stopping() ?
							  "active list not read to its end: "
							  "shutting down" :
							  "active list cut off "
							  "by the news server",
							  -1, ERROR_LOCATION);
				}
			}
		}
		catch(ResponseError & re) {
			_active_incomplete = true;
			slog.p(Logger::Error)
			    << "retrieval of activedb failed for "
			    << _ServerList->entries[i].hostname << ":"
			    << _ServerList->entries[i].servicename << "\n";
		}
		catch(SystemError & se) {
			_active_incomplete = true;
			slog.p(Logger::Warning)
			    << "connection to "
			    << _ServerList->entries[i].hostname << ":"
			    << _ServerList->entries[i].
			    servicename << " failed\n";
		}
		catch(const CorruptDBError &) {
			// not this news server's fault, and the lists stored
			// before are gone too (see CServer::active)
			throw;
		}
		catch(Error & e) {
			_active_incomplete = true;
			slog.p(Logger::Alert)
			    <<
			    "UNEXPECTED EXCEPTION WHILE RETRIEVING ACTIVEDB FROM "
			    << _ServerList->entries[i].
			    hostname << ":" << _ServerList->entries[i].
			    servicename <<
			    "\nPLEASE REPORT THIS AT https://github.com/go-while/NewsCache/issues\n";
			e.print();
		}
	}
	// No individual reply makes a multi-server list fresh: the whole
	// refresh is stamped once, here, when every server answered. An
	// incomplete one is stamped by CServer::active with the retry time
	// (stamping it here too could, after a signal between the two checks,
	// turn an unfinished first fill's marker into INVALIDATED).
	// (forced: a stamp still to come, from before the clock was put
	// back, must not stay)
	_active_any_complete = any_complete;
	if (!_active_incomplete && any_complete && !sockstream::stopping())
		_ActiveDB->setmtime(nvtime(NULL), 1);
	return _ActiveDB;
}

GroupInfo *RServer::groupinfo(const char *name)
{
	VERB(slog.
	     p(Logger::Debug) << "RServer::groupinfo(" << name << ")\n");
	static GroupInfo agroup;

	ASSERT(if (strlen(name) > 510) {
	       throw
	       AssertionError
	       ("RServer::groupinfo: name of newsgroup too long\n",
		ERROR_LOCATION);}
	);

	// If the newsgroup cannot be found within the active database
	// reload the database from the news server and try again.
	if (_ActiveDB->get(name, &agroup) < 0) {
		selectgroup(name, 1);
		agroup = _CurrentGroup;
	}
	return &agroup;
}

Newsgroup *RServer::getgroup(const char *name)
{
	VERB(slog.
	     p(Logger::Debug) << "RServer::getgroup(" << name << ")\n");

	selectgroup(name);
	RNewsgroup *grp = new RNewsgroup(this, _OverviewFormat, name);
	grp->setsize(_CurrentGroup.first(), _CurrentGroup.last());
	return grp;
}

void RServer::listgroup(const char *gname, char *lstgrp,
			artnum_t f, artnum_t l)
{
	VERB(slog.
	     p(Logger::
	       Debug) << "RServer::listgroup(" << gname << ",...)\n");
	const char *p;
	artnum_t i;
	string resp, line;

	selectgroup(gname);
	if (_CurrentServer->nntpflags & MPListEntry::F_LISTGROUP) {
		// Only the numbers in [f,l] (RFC 3977 range), not the whole
		// group: a binary group has billions of numbers.
		char buf[MAXGROUPNAMELEN + 64];
		snprintf(buf, sizeof(buf), "listgroup %s %llu-%llu\r\n", gname,
			 (unsigned long long) f, (unsigned long long) l);
		resp = issue(buf, NULL);
		p = resp.c_str();
		if (!NNTP_ISCODE(p, "211")) {
			// Only a reply that says LISTGROUP isn't supported (see
			// reply_unsupported: 500, 501, 503, a positive one other
			// than 211) switches it off for this process. A refusal
			// such as 403 or 502 is a failure of this request
			// (CNewsgroup::listgroup doesn't mark the range), and the
			// next synchronization asks again. (Any reply but 211
			// switched it off: after a 403, the next synchronization
			// in the same session skipped LISTGROUP and marked the
			// range for the whole group timeout.)
			if (reply_unsupported(resp))
				_CurrentServer->nntpflags &= ~MPListEntry::F_LISTGROUP;
			string c(buf), e("211");
			reply_unexpected(resp);
			throw ResponseError(c, e, resp);
		}

		ReplyBudget budget(range_reply_rows(f, l), UINT64_MAX, RANGE_REPLY_SECONDS);
		try {
			ReplyReadGuard reply(*_pServerStream, RANGE_REPLY_SECONDS);
			for (;;) {
				size_t wire_bytes = 0;
				nlreadline(*_pServerStream, line, 1, NNTP_MAXLINE, &wire_bytes);
				if (budget.expired())
					throw ReplyLimitError(budget);
				if (!_pServerStream->good() && _pServerStream->reply_expired())
					throw ReplyLimitError(budget, true);
				if (!_pServerStream->good())
					throw SystemError("error while reading from server",
							  errno, ERROR_LOCATION);
				if (line == ".\r\n") {
					if (!budget.finish(wire_bytes))
						throw ReplyLimitError(budget);
					break;
				}
				if (!budget.add(wire_bytes))
					throw ReplyLimitError(budget);
				i = leading_artnum(line.data());
				if (i && f <= i && i <= l)
					lstgrp[i - f] = 1;
			}
			reply.finish();
		} catch(const ReplyLimitError &e) {
			slog.p(Logger::Error) << _CurrentServer->hostname
			    << ": LISTGROUP: " << e._errtext << "\n";
			reply_unread();
			throw;
		} catch(...) {
			reply_unread();
			throw;
		}
	} else {
		for (i = f; i <= l; i++) {
			lstgrp[i - f] = 1;
		}
	}
}

/*
 * One LISTGROUP gname a-b, the group selected: the numbers in [a,b] go to
 * *os unless os is NULL; the lowest goes to *first and the highest to
 * *last, unless they are NULL (0 if there are none). Returns how many
 * there were. limit (a probe, see probelisted): after limit numbers of
 * [a,b], a reply that goes on isn't read further: the connection is
 * closed (the next request opens a new one and selects the group again)
 * and *cut set. Throws ResponseError for anything but 211, ReplyLimitError
 * (the connection closed, *os set bad: part of the list may be on the
 * wire) and SystemError.
 */
uint64_t RServer::liststep(const char *gname, artnum_t a, artnum_t b,
			   ostream * os, artnum_t * first, artnum_t * last,
			   uint64_t limit, bool *cut)
{
	char buf[MAXGROUPNAMELEN + 64];
	string resp, line;
	artnum_t i;
	uint64_t rows = 0;
	bool stop = false;

	if (first)
		*first = 0;
	if (last)
		*last = 0;
	if (cut)
		*cut = false;
	snprintf(buf, sizeof(buf), "listgroup %s %llu-%llu\r\n", gname,
		 (unsigned long long) a, (unsigned long long) b);
	resp = issue(buf, NULL);
	if (!NNTP_ISCODE(resp.c_str(), "211")) {
		string c(buf), e("211");
		// (and LISTGROUP is no use with this server, as in
		// listgroup(): else every step made a new connection)
		if (reply_unexpected(resp) || NNTP_ISCODE(resp.c_str(), "400"))
			_CurrentServer->nntpflags &= ~MPListEntry::F_LISTGROUP;
		throw ResponseError(c, e, resp);
	}
	ReplyBudget budget(range_reply_rows(a, b), UINT64_MAX, RANGE_REPLY_SECONDS);
	try {
		ReplyReadGuard reply(*_pServerStream, RANGE_REPLY_SECONDS);
		for (;;) {
			if (os && !os->good())
				throw SystemError("LISTGROUP client disconnected", -1,
						  ERROR_LOCATION);
			size_t wire_bytes = 0;
			nlreadline(*_pServerStream, line, 1, NNTP_MAXLINE, &wire_bytes);
			if (budget.expired())
				throw ReplyLimitError(budget);
			if (!_pServerStream->good() && _pServerStream->reply_expired())
				throw ReplyLimitError(budget, true);
			if (!_pServerStream->good())
				throw SystemError("error while reading from server",
						  errno, ERROR_LOCATION);
			if (line == ".\r\n") {
				if (!budget.finish(wire_bytes))
					throw ReplyLimitError(budget);
				break;
			}
			if (limit && rows >= limit) {
				stop = true;
				break;
			}
			if (!budget.add(wire_bytes))
				throw ReplyLimitError(budget);
			i = leading_artnum(line.data());
			if (i && a <= i && i <= b) {
				if (os)
					*os << i << "\r\n";
				if (first && (!*first || i < *first))
					*first = i;
				if (last && i > *last)
					*last = i;
				rows++;
			}
		}
		if (!stop)
			reply.finish();
	} catch(const ReplyLimitError &e) {
		slog.p(Logger::Error) << _CurrentServer->hostname
		    << ": LISTGROUP: " << e._errtext << "\n";
		reply_unread();
		// The status or part of the reply may already be on the wire.
		// Do not let callers append a success terminator after this error.
		if (os)
			os->setstate(std::ios::badbit);
		throw;
	} catch(...) {
		reply_unread();
		throw;
	}
	if (stop) {
		// (the reply guard is gone: the stream can go)
		slog.p(Logger::Info) << _CurrentServer->hostname << ": LISTGROUP "
		    << gname << " " << a << "-" << b << ": enough after "
		    << rows << " numbers, closing the connection\n";
		_pServerStream->abort();
		delete _pServerStream;
		_pServerStream = NULL;
		if (cut)
			*cut = true;
	}
	return rows;
}

void RServer::printlistgroup(const char *gname, ostream & os,
			     artnum_t f, artnum_t l, artnum_t *next)
{
	VERB(slog.p(Logger::Debug) << "RServer::printlistgroup(" << gname
	     << "," << f << "-" << l << ")\n");
	artnum_t a, b;
	uint64_t step = LISTGROUP_STEP_ROWS, rows;
	// when a number last went to the client (see LISTGROUP_IDLE_SECONDS)
	WalkGuard guard;

	*next = f;
	if (f > l)
		return;
	selectgroup(gname);
	// In steps (see next_listgroup_step), each with its own row budget
	// and deadline, however many numbers the group has.
	for (a = f;; a = b + 1) {
		b = l - a < step ? l : a + (step - 1);
		*next = a;
		if (guard.idle()) {
			slog.p(Logger::Error) << _CurrentServer->hostname
			    << ": LISTGROUP " << gname << ": no number for "
			    << LISTGROUP_IDLE_SECONDS << " s, giving up at "
			    << a << "\n";
			// nothing of this step is on the wire: the caller answers
			// 403, or closes if earlier steps were sent
			throw SystemError("LISTGROUP: no number from the news server for "
					  "too long", -1, ERROR_LOCATION);
		}
		if (!os.good() || client_gone())
			throw SystemError("LISTGROUP client disconnected", -1,
					  ERROR_LOCATION);
		if (!(_CurrentServer->nntpflags & MPListEntry::F_LISTGROUP))
			throw ResponseError("listgroup", "211", "not supported");
		rows = liststep(gname, a, b, &os, NULL, NULL, 0, NULL);
		if (b >= l)
			break;
		if (rows)
			guard.progress();
		step = next_listgroup_step(step, rows);
	}
	*next = 0;
}

/*
 * Where a walk through a stretch without articles goes on: the lowest
 * number in [f,l] that the news server lists for gname, or with down the
 * highest; 0 if it lists none there. LISTGROUP in steps that grow 16-fold
 * from 160000 numbers up to LISTGROUP_MAX_STEP (next_listgroup_step),
 * upwards from f or downwards from l: 10^10 empty numbers take about 100
 * requests, not 10^6 of OVERVIEW_CHUNK numbers.
 *
 * A step that runs from the gap into a block of articles could list up
 * to 10^8 numbers. Upwards only the first one is needed: the rest of the
 * reply is read only up to OVERVIEW_CHUNK numbers, then the connection is
 * closed (liststep's limit). Downwards the highest one is needed, the
 * last of the reply: a step cut off that way is halved from the top
 * until one is read to its end, at most about 14 more steps.
 *
 * false when it can't tell (no LISTGROUP, a LISTGROUP refused, a step
 * that ran into its reply limits): *at is then the first number, in the
 * walk's direction, not known to be empty, and the caller goes on one
 * chunk (or number) after the other. Throws what check_walk throws, and
 * SystemError.
 */
bool RServer::probelisted(const char *gname, artnum_t f, artnum_t l,
			  bool down, const WalkGuard & guard, artnum_t * at)
{
	VERB(slog.p(Logger::Debug) << "RServer::probelisted(" << gname
	     << "," << f << "-" << l << (down ? ",down" : "") << ")\n");
	uint64_t step = OVERVIEW_CHUNK;
	artnum_t a = f, b = l, sa, sb, lo, hi, first, last;
	bool cut;

	*at = 0;
	if (f > l)
		return true;
	*at = down ? l : f;	// (if GROUP fails: can't tell, from the start)
	try {
		selectgroup(gname);
		// [a,b]: not known to be empty
		for (;;) {
			step = next_listgroup_step(step, 0);
			if (down) {
				sb = b;
				sa = b - a < step ? a : b - (step - 1);
				*at = sb;
			} else {
				sa = a;
				sb = b - a < step ? b : a + (step - 1);
				*at = sa;
			}
			check_walk(guard, gname, *at);
			if (!(_CurrentServer->nntpflags & MPListEntry::F_LISTGROUP))
				return false;
			liststep(gname, sa, sb, NULL, &first, &last,
				 down ? OVERVIEW_CHUNK : OVERVIEW_CHUNK + 1, &cut);
			if (!down) {
				if (first) {
					*at = first;
					return true;
				}
				if (sb >= b) {
					*at = 0;
					return true;
				}
				a = sb + 1;
				continue;
			}
			if (last && !cut) {
				*at = last;
				return true;
			}
			if (last) {
				// the highest is in [last, sb]
				lo = last;
				hi = sb;
				break;
			}
			if (sa <= a) {
				*at = 0;
				return true;
			}
			b = sa - 1;
		}
		// Down, a step cut off: lo is listed, above hi nothing is.
		for (;;) {
			artnum_t mid = hi - lo < OVERVIEW_CHUNK ? lo :
			    lo + (hi - lo) / 2 + 1;
			*at = hi;
			check_walk(guard, gname, hi);
			if (!(_CurrentServer->nntpflags & MPListEntry::F_LISTGROUP))
				return false;
			liststep(gname, mid, hi, NULL, &first, &last, OVERVIEW_CHUNK,
				 &cut);
			if (last && !cut) {
				*at = last;
				return true;
			}
			if (mid == lo)
				return false;	// (the server's list changed)
			if (last)
				lo = last;
			else
				hi = mid - 1;
		}
	}
	catch(const ResponseError & e) {
		// (500, 501, 503 to LISTGROUP: not supported; others, e.g. 502 by
		// policy, or any refused GROUP: not for us. The overview records
		// still tell.)
		if (strncasecmp(e._command.c_str(), "listgroup", 9) == 0 &&
		    listgroup_unsupported(e))
			_CurrentServer->nntpflags &= ~MPListEntry::F_LISTGROUP;
		else
			slog.p(Logger::Notice) << _CurrentServer->hostname
			    << ": " << e._command << " answered " << e._got
			    << ", going on without it\n";
		return false;
	}
	catch(const ReplyLimitError &) {
		// (logged; the connection is closed, the next request opens a
		// new one)
		return false;
	}
}

/*
 * Some providers return at most so many overview records per OVER,
 * whatever the range. Asks again after the last record received until
 * the range is done or a reply has no records; otherwise the rest of
 * the range was taken for articles without a record. A server that
 * returns the whole range costs one more request (answered 423) only
 * when the range ends in numbers without articles.
 *
 * All the replies count against chunk (see ChunkBudget), which a caller
 * that asks for several runs of one chunk gives each of them; without
 * one, [fst,lst] (one chunk at most) gets its own. A server that moves
 * the next request up by one number at a time can't make the replies
 * add up to far more than the range, or go on for longer than it.
 */
void RServer::overviewdb(Newsgroup * ng, artnum_t fst,
			 artnum_t lst, ReplyBudget * chunk)
{
	ChunkBudget own(fst, lst);

	if (!chunk)
		chunk = &own;
	for (;;) {
		artnum_t h = overviewrange(ng, fst, lst, *chunk);
		if (h < fst || h >= lst)
			return;
		fst = h + 1;
	}
}

artnum_t RServer::overviewrange(Newsgroup * ng, artnum_t fst,
				artnum_t lst, ReplyBudget & chunk)
{
	VERB(slog.p(Logger::Debug) << "RServer::overviewrange(*ng,"
	     << fst << "-" << lst << ")\n");
	ASSERT(if (!ng) {
	       throw
	       AssertionError
	       ("RServer::overviewdb: ng parameter is a null-pointer",
		ERROR_LOCATION);}
	);

	char buf[513];
	string resp;
	const char *p;
	const char *fmt;
	// OVER refused here with a reply that doesn't say it is unsupported
	// (403, 480 without a login, a rate limit; see reply_unsupported):
	// XOVER is tried instead, for this request only. Each command is
	// sent at most once per call.
	bool over_refused = false;
	string refused_cmd, refused;

	if (chunk.expired()) {
		// (in an earlier run or reply of the chunk) Before GROUP too:
		// nothing is sent, the connection stays as it is.
		ReplyLimitError e(chunk, true);
		slog.p(Logger::Error) << ng->name() << ": OVER: " << e._errtext
		    << "\n";
		throw e;
	}
	selectgroup(ng->name());
	for (;;) {
		// (a server whose CAPABILITIES doesn't list OVER gets XOVER)
		const bool over = (_CurrentServer->nntpflags & MPListEntry::F_OVER)
		    && !over_refused && (!_over_unlisted ||
		    !(_CurrentServer->nntpflags & MPListEntry::F_XOVER));
		fmt = over ? "over %llu-%llu\r\n" : "xover %llu-%llu\r\n";
		if (!over && !(_CurrentServer->nntpflags & MPListEntry::F_XOVER)) {
			if (over_refused)
				throw ResponseError(refused_cmd, "224", refused);
			slog.
			    p(Logger::
			      Critical) <<
			    "remote news server neither implements OVER nor XOVER\n";
			throw
			    NSError
			    ("news server neither implements OVER nor XOVER",
			     ERROR_LOCATION);
		}

		snprintf(buf, sizeof(buf), fmt, (unsigned long long) fst,
			 (unsigned long long) lst);
		resp = issue(buf, NULL);
		p = resp.c_str();
		if (NNTP_ISCODE(p, "224")) {
			artnum_t r;
			// (no longer than what is left of the chunk's time)
			unsigned int seconds = chunk.seconds_left();
			if (seconds > RANGE_REPLY_SECONDS)
				seconds = RANGE_REPLY_SECONDS;
			ReplyBudget budget(range_reply_rows(fst, lst), UINT64_MAX,
					   seconds);
			budget.within(&chunk);
			try {
				if (!seconds)
					throw ReplyLimitError(budget, true);
				ReplyReadGuard reply(*_pServerStream, seconds);
				r = ng->readoverdb(*_pServerStream, budget, fst, lst);
				reply.finish();
			}
			catch(const ReplyLimitError &e) {
				slog.p(Logger::Error) << _CurrentServer->hostname
				    << ": OVER: " << e._errtext << "\n";
				reply_unread();
				throw;
			}
			catch(...) {
				reply_unread();
				throw;
			}
			if (!_pServerStream->good()) {
				// cut off: the range isn't complete
				reply_unread();
				throw SystemError(sockstream::stopping() ?
						  "overview not read to its end: "
						  "shutting down" :
						  "overview cut off by the news "
						  "server", -1, ERROR_LOCATION);
			}
			return r;
		}
		if (NNTP_ISCODE(p, "502")) {
			throw NotAllowedError(resp, ERROR_LOCATION);
		}
		if (NNTP_ISCODE(p, "412")) {
			slog.
			    p(Logger::
			      Warning) <<
			    "newsgroup disappeared while working on it\n";
			throw NoSuchGroupError("no such group",
					       ERROR_LOCATION);
		}
		// No articles in the range: 423 (RFC 3977), 420 (RFC 2980).
		// NewsCache asks for ranges that may be empty, this is no
		// reason to try XOVER instead of OVER, or to give up.
		if (NNTP_ISCODE(p, "423") || NNTP_ISCODE(p, "420"))
			return 0;
		// Anything else: the other command is tried. A positive reply
		// other than 224 may come with a block, so its connection is
		// closed first; the next try makes a new one.
		reply_unexpected(resp);
		if (!reply_unsupported(resp)) {
			// Not now (403, 480 without a login, ...): this request
			// fails, unless XOVER gives the records, but OVER and
			// XOVER stay on for the next one. They were turned off
			// for the rest of the process: after a 403 to OVER and
			// one to XOVER every later request failed with "neither
			// OVER nor XOVER" without asking the server (updatenews:
			// every later group of the run).
			if (!over) {
				string c(buf), e("224");
				throw ResponseError(c, e, resp);
			}
			// (logged once per process, a client session or an
			// updatenews run: a server that refuses OVER for good
			// costs one refused OVER per request, which this line
			// shows without a line for each)
			static bool over_refused_logged = false;
			if (!over_refused_logged) {
				over_refused_logged = true;
				slog.p(Logger::Notice) << "news server "
				    << _CurrentServer->hostname
				    << " refused OVER (" << resp << ")"
				    << ((_CurrentServer->nntpflags &
					 MPListEntry::F_XOVER) ?
					", XOVER instead" : "")
				    << "; logged once, OVER is asked again\n";
			}
			over_refused = true;
			refused_cmd = buf;
			refused = resp;
			continue;
		}
		// (500, 501, 503, a positive reply: not supported, for the
		// rest of the process)
		if (over)
			_CurrentServer->nntpflags &= ~MPListEntry::F_OVER;
		else
			_CurrentServer->nntpflags &= ~MPListEntry::F_XOVER;
	}
}

void RServer::article(const char *gname, artnum_t nbr, Article * art)
{
	VERB(slog.p(Logger::Debug) << "RServer::article(" << nbr << ")\n");
	char buf[513];
	const char *p;
	string resp;

	selectgroup(gname);

	snprintf(buf, sizeof(buf), "article %llu\r\n",
		 (unsigned long long) nbr);
	resp = issue(buf, NULL);
	p = resp.c_str();
	if (strncmp(p, "220", 3) != 0) {
		// 412: connect() found the newsgroup gone (selected above)
		if (NNTP_ISCODE(p, "412") && !_CurrentGroup.name()[0])
			throw NoSuchGroupError("no such group", ERROR_LOCATION);
		// 420 -"- since we specified the article nbr
		// 430 is for a message-ID, but some binary servers send it here
		// too
		if (NNTP_ISCODE(p, "423") || NNTP_ISCODE(p, "430"))
			throw NoSuchArticleError(resp, ERROR_LOCATION);
		string c(buf), e("220");
		reply_unexpected(resp);
		throw ResponseError(c, e, resp);
	}
	readarticle(art);
	art->setnbr(nbr);
}

void RServer::article(const char *id, Article * art)
{
	VERB(slog.p(Logger::Debug) << "RServer::article(" << id << ")\n");
	const char *p;
	string resp;

	// Not a fixed buffer: a long message-ID cut the command off with its
	// CRLF, and the server waited for the end of the line.
	const string cmd = string("article ") + id + "\r\n";
	const char * const buf = cmd.c_str();
	if (_CurrentServer) {
		resp = issue(buf, NULL);
		p = resp.c_str();
		if (strncmp(p, "220", 3) == 0) {
			readarticle(art);
			art->setnbr(0);
			return;
		}
		// 412 cannot happen since we specified the article id
		// 420 -"- since we specified the article id
		// 423 -"- since we specified the article id, not the art nbr
		if (strncmp(p, "430", 3) != 0) {
			slog.p(Logger::Notice)
			    <<
			    "illegal response code to <article <id>> request\n"
			    << p;
			reply_unexpected(resp);
		}
	}
	// check whether the article can be found at one of the other
	// news servers
	MPListEntry *cs = _CurrentServer;

	for (unsigned int i = 0; i < _ServerList->entries.size(); i++) {
		if (cs == &(_ServerList->entries[i]) ||
		    !_ServerList->entries[i].hostname[0])
			continue;
		setserver(&(_ServerList->entries[i]));
		connect();
		resp = issue(buf, NULL);
		p = resp.c_str();
		if (strncmp(p, "220", 3) == 0) {
			readarticle(art);
			art->setnbr(0);
			return;
		}
		if (strncmp(p, "430", 3) != 0) {
			slog.p(Logger::Notice)
			    <<
			    "illegal response code to <article <id>> request\n"
			    << p;
			reply_unexpected(resp);
		}
	}
	throw NoSuchArticleError(resp, ERROR_LOCATION);
}

void RServer::post(MPListEntry * srvr, Article * article)
{
	string resp, cmd;
	const char *p;

	VERB(slog.p(Logger::Debug) << "RServer::post({"
	     << srvr->hostname << "," << srvr->servicename << "}\n");

	setserver(srvr);	// clears current group selection
	connect();

	string msgid;
	bool have_msgid = true;
	try {
		msgid = article->getfield("message-id:");
	}
	catch(const NoSuchFieldError &) {
		have_msgid = false;
		VERB(slog.
		     p(Logger::
		       Debug) << "RServer::post message-id not found\n");
	}

	// true once the article was sent and its reply lost
	bool resend = false;
	for (int i = _CurrentServer->retries + 1;;) {
		// Before posting an article, we check whether the news server
		// has it already: POST doesn't tell a duplicate apart from
		// other refusals (441). Again before each resend: when the
		// reply to the article was lost, the first copy may have
		// arrived, and the second got 441, so the client was told the
		// article was refused (postspooled moved it to .badArticles).
		// A STAT that fails (no reply, an unexpected one) says nothing
		// about the article: the error goes to the caller, which
		// queues it in the spool. Without a Message-ID, or from a
		// server that refuses STAT (502, 480), there is no way to
		// ask, and the article is sent again (at least once).
		if (have_msgid) {
			// not a fixed buffer, see RServer::article(id)
			cmd = "stat " + msgid + "\r\n";
			resp = issue(cmd.c_str(), NULL);
			p = resp.c_str();
			if (strncmp(p, "223", 3) == 0) {
				if (resend)
					slog.p(Logger::Notice) << "news server "
					    << _CurrentServer->hostname << " has "
					    << msgid << " already, the reply to it "
					    "was lost: not sent again\n";
				throw DuplicateArticleError("Response 223",
							    ERROR_LOCATION);
			} else if (strncmp(p, "430", 3) != 0) {
				if (strncmp(p, "423", 3) == 0) {
					// some broken newsservers (like
					// groups.gandi.net) appear to return
					// 423 instead of 430 - log it and
					// carry on
					slog.p(Logger::Notice)
					    <<
					    "illegal response code to <stat <id>> request\n"
					    << p;
				} else if (NNTP_ISCODE(p, "502") ||
					   NNTP_ISCODE(p, "480")) {
					// An account that may post but not
					// read (a PostTo server): no way to
					// ask. The article goes out as one
					// without a Message-ID would, at
					// least once; it was queued instead,
					// and every later try asked again.
					slog.p(Logger::Notice) << "news server "
					    << _CurrentServer->hostname
					    << " refuses STAT (" << resp
					    << "), posting " << msgid
					    << " without asking for it\n";
					have_msgid = false;
				} else {
					string c(cmd), e("223|430");
					reply_unexpected(resp);
					throw ResponseError(c, e, resp);
				}
			}
		}
		resp = issue("post\r\n", NULL);
		p = resp.c_str();
		if (strncmp(p, "340", 3) != 0) {
			if (strncmp(p, "440", 3) == 0)
				throw NotAllowedError(resp,
						      ERROR_LOCATION);
			reply_unexpected(resp);
			throw ResponseError("post\r\n", "[34]40", resp);
		}
		*_pServerStream << *article << ".\r\n" << flush;
		readstatus(resp, 1);
		if (_pServerStream->good())
			break;
		stop_check();

		// If we have lost the connection to the news server, we try
		// to reconnect to the server and reissue the command.
		slog.
		    p(Logger::
		      Warning) <<
		    "lost connection to news server unexpectedly\n";
		for (;;) {
			i--;
			if (i == 0) {
				// (as in issue(): the broken connection goes)
				disconnect();
				throw
				    SystemError
				    ("maximum number of retries reached while trying to post an article",
				     -1, ERROR_LOCATION);
			}
			disconnect();
			try {
				connect();
				break;
			}
			catch(SystemError & se) {
				if (sockstream::stopping())
					throw;
			}
		}
		resend = true;
	}

	p = resp.c_str();
	if (strncmp("240", p, 3) != 0) {
		if (strncmp("440", p, 3) == 0)
			throw NotAllowedError(resp, ERROR_LOCATION);
		if (strncmp("441", p, 3) == 0)
			throw PostingFailedError(resp, ERROR_LOCATION);
		reply_unexpected(resp);
		throw ResponseError("post\r\n", "[23]40,44[01]", resp);
	}
}

#define TOBASE36(i,j,p) while(j) {\
	(i)=(j)%36; (j)/=36;\
	if((i)<10) *(p)++='0'+(i);\
	else *(p)++='a'+(i)-10;\
}

// RFC 5322 dates use English weekday/month names regardless of LC_TIME.
static bool post_date_utc(char *buf, size_t size)
{
	static const char *const weekdays[] = {"Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"};
	static const char *const months[] = {"Jan", "Feb", "Mar", "Apr", "May", "Jun",
					     "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"};
	time_t now = time(NULL);
	struct tm utc;
	if (now == (time_t) -1 || !gmtime_r(&now, &utc))
		return false;
	if (utc.tm_wday < 0 || utc.tm_wday > 6 || utc.tm_mon < 0 || utc.tm_mon > 11 ||
	    utc.tm_year < 0 || utc.tm_year > 8099) {
		errno = EOVERFLOW;
		return false;
	}
	int n = snprintf(buf, size, "%s, %02d %s %04d %02d:%02d:%02d +0000",
			 weekdays[utc.tm_wday], utc.tm_mday, months[utc.tm_mon],
			 utc.tm_year + 1900, utc.tm_hour, utc.tm_min, utc.tm_sec);
	if (n < 0)
		return false;
	if ((size_t) n >= size) {
		errno = EOVERFLOW;
		return false;
	}
	return true;
}

int RServer::post(Article * article)
{
	VERB(slog.p(Logger::Debug) << "RServer::post(Article)\n");

	// do some sanity checks
	string newsgroups;
	// A news server that ends a line at a lone CR would see the article
	// end there and read the rest as commands on our connection. ns_post
	// refuses such an article, and one an older version spooled is read
	// back with Article::read, which replaces the CR; this keeps any other
	// way here from sending one (postspooled moves it to .badArticles).
	if (article->has_bare_cr_or_nul())
		throw InvalidArticleError("NUL or CR outside CRLF in the article",
					  ERROR_LOCATION);
	// An offline destination may queue the article after checking only
	// the required fields. Reject posts with no blank line anywhere.
	const char *text = article->c_str();
	if (!strstr(text, "\n\r\n") && !strstr(text, "\n\n"))
		throw InvalidArticleError("no blank line after article headers",
					  ERROR_LOCATION);
	try {
		if (!article->has_field("from:"))
			throw InvalidArticleError("no from field",
						  ERROR_LOCATION);
		if (!article->has_field("subject:"))
			throw InvalidArticleError("no subject field",
						  ERROR_LOCATION);
		newsgroups = article->getfield("newsgroups:");
	}
	catch(NoSuchFieldError & n) {
		throw InvalidArticleError("no newsgroups field",
					  ERROR_LOCATION);
	}

	static int pc = 1;
	char buf[MAXHOSTNAMELEN + 256];
	// "Message-ID: <newscache$" + mid + ">\r\n"
	char msgid[FQDN_BUFSIZE + 128];
	MPListEntry **mpe;
	MPListEntry *c;
	int sc = 0, i;
	bool needmsgid = false;

	//FIXME! We should use the path field here, or introduce a 
	//FIXME! new field that shows the cache-posting-chain
	if (nntp_posting_host[0]) {
		// Every X-NNTP-Posting-Host of the client goes, not only the
		// first: a second one stayed next to ours. All in one pass:
		// removing them one at a time scanned the head again for each
		// one, so many of them behind a large header cost seconds to
		// minutes of CPU for one POST.
		article->removefields("X-NNTP-Posting-Host:");
		// The header line is sent as it is: a CR or LF in the host
		// would end it, or the article ("\r\n.\r\n"), and the news
		// server would read the rest as commands. NewsCache checks the
		// name the client's reverse zone gives; this is the second
		// line of defence.
		bool clean = true;
		for (const char *h = nntp_posting_host; *h; ++h)
			if ((unsigned char) *h <= ' ' || (unsigned char) *h >= 127)
				clean = false;
		if (clean) {
			snprintf(buf, sizeof(buf), "X-NNTP-Posting-Host: %s\r\n",
				 nntp_posting_host);
			article->setfield("X-NNTP-Posting-Host:", buf);
		} else
			slog.p(Logger::Error) << "X-NNTP-Posting-Host left out: "
			    "the client's host has a space or control character\n";
	}

	if ((mpe =
	     (MPListEntry **) malloc(_ServerList->entries.size() *
				     sizeof(MPListEntry *))) == NULL) {
		throw
		    SystemError("cannot allocate buffer for post servers",
				errno, ERROR_LOCATION);
	}

	// The same split as the PostTo check in NewsCache (split_newsgroups).
	// This used to split on white space too, so "a b" went to the servers
	// of both a and b while the check had only looked at a.
	std::vector < std::string > groups;
	if (!split_newsgroups(newsgroups, groups)) {
		slog.p(Logger::Info) << "invalid newsgroups field: "
		    << newsgroups << "\n";
		free(mpe);
		throw InvalidArticleError("invalid newsgroups field",
					  ERROR_LOCATION);
	}
	for (std::vector < std::string >::size_type g = 0; g < groups.size();
	     g++) {
		c = _ServerList->postserver(groups[g].c_str());
		if (c) {
			i = 0;
			while (i < sc && c != mpe[i])
				i++;
			if (i == sc) {
				needmsgid |= !(c->flags & MPListEntry::F_DONTGENMSGID);
				mpe[sc] = c;
				sc++;
			}
		} else {
			slog.p(Logger::Info)
			    << "posting to unknown newsgroup: " << groups[g]
			    << "\n";
		}
	}

	if (!sc) {
		slog.p(Logger::Info) << "no news server configured for "
		    << newsgroups << "\n";
		free(mpe);
		throw InvalidArticleError("no valid newsgroup",
					  ERROR_LOCATION);
	}

	// we need a msg-id if posting to more than one server to avoid
	// duplicates
	needmsgid |= (sc > 1);
	if (needmsgid && !article->has_field("message-id:")) {
		struct timeval tv;
		int j;
		// three base-36 numbers, "$$@" and the host name
		char mid[FQDN_BUFSIZE + 64];
		char *p;
		p = mid;
		gettimeofday(&tv, NULL);
		TOBASE36(i, tv.tv_sec, p);
		*p++ = '$';

		j = getpid();
		TOBASE36(i, j, p);
		*p++ = '$';

		// the macro divides its argument down to 0: convert a copy,
		// or the counter would restart at 1 after every post
		j = pc;
		TOBASE36(i, j, p);
		*p++ = '@';
		// RFC 3977 limits the complete Message-ID, including < and >,
		// to 250 octets. Preserve the hostname when it fits; otherwise
		// use its deterministic MD5 without changing time/pid/counter.
		const char *hostname = nntp_hostname;
		char hosthash[33];
		if (sizeof("<newscache$") - 1 + (size_t) (p - mid) +
		    strlen(hostname) + 1 > 250) {
			MD5_CTX ctx;
			unsigned char digest[16];
			static const char hex[] = "0123456789abcdef";
			MD5Init(&ctx);
			MD5Update(&ctx, (const unsigned char *) hostname, strlen(hostname));
			MD5Final(digest, &ctx);
			for (size_t k = 0; k < sizeof(digest); k++) {
				hosthash[k * 2] = hex[digest[k] >> 4];
				hosthash[k * 2 + 1] = hex[digest[k] & 15];
			}
			hosthash[32] = '\0';
			hostname = hosthash;
		}
		snprintf(p, sizeof(mid) - (p - mid), "%s", hostname);
		pc++;

		// Both buffers are sized for the longest host name
		// (FQDN_BUFSIZE), so neither can be cut short.
		if (snprintf(msgid, sizeof(msgid),
			     "Message-ID: <newscache$%s>\r\n", mid) <
		    (int) sizeof(msgid))
			article->setfield("Message-ID:", msgid);
	}

	// Multiple injecting agents must receive identical Message-ID, Date and
	// Injection-Date. Add missing dates once, before either posting or spooling
	// any copy. With a single injector, leave this to that injector.
	if (sc > 1 && (!article->has_field("date:") ||
		       !article->has_field("injection-date:"))) {
		char date[64], field[96];
		if (!post_date_utc(date, sizeof(date))) {
			free(mpe);
			throw SystemError("cannot create posting date", errno, ERROR_LOCATION);
		}
		if (!article->has_field("date:")) {
			snprintf(field, sizeof(field), "Date: %s\r\n", date);
			article->setfield("Date:", field);
		}
		if (!article->has_field("injection-date:")) {
			snprintf(field, sizeof(field), "Injection-Date: %s\r\n", date);
			article->setfield("Injection-Date:", field);
		}
	}

	int posts = 0, spool = 0, err = 0;
	i = 0;
	// Error classification:
	// * Duplicate Articles ... Since we use our hostname and people should 
	//   be forbidden to use wrong hostnames, we assume that a duplicate 
	//   article means that the article arrived already somehow on that 
	//   server.
	// * NotAllowed ... user wants to post to a private newsgroup
	// * PostingFailed ... user submitted badly formatted article
	// * Response, System ... problem on remote site occurred
	//
	//FIX! If this library should be used for other purposes than just 
	//FIX! for NewsCache, errors should be resolved using a callback
	//FIX! class!
	do {
		try {
			if (mpe[i]->flags & MPListEntry::F_OFFLINE) {
				++spool;
			} else {
				post(mpe[i], article);
				++posts;
			}
		}
		catch(DuplicateArticleError & dae) {
			++posts;
		}
		catch(NotAllowedError & nae) {
			err |= 1;
		}
		catch(PostingFailedError & pfe) {
			err |= 2;
		}
		catch(ResponseError & re) {
			++spool;
		}
		catch(SystemError & se) {
			++spool;
		}
		catch(Error & e) {
			err |= 4;
		}
		++i;
	} while (i < sc);

	free(mpe);
	// A server not reached keeps the article for the next run, even when
	// another refused it: that refusal doesn't concern this server.
	if (spool)
		return -1;
	if (!err)
		return 0;
	if (!posts) {
		throw
		    InvalidArticleError
		    ("illegaly formatted article or no post permission",
		     ERROR_LOCATION);
	}
	// Hm, on some news servers posting succeeded on others not. 
	// What should we do now? Spool it to the error-log?
	//FIXME! Report posting as OK and send mail to posting indicating the 
	//FIXME! failure.
	return -2;
}

#undef TOBASE36

//********************
//***   CServer
//********************
CServer::CServer(const char *spooldir, MPList * serverlist)
{
	_refresh_fd = -1;
	_refresh_locked = false;
	_active_missing = false;
	_retry_stamps = true;
	VERB(slog.
	     p(Logger::
	       Debug) << "CServer::CServer(" << spooldir <<
	     ",*serverlist)\n");
	char buf[MAXPATHLEN];

	ASSERT(if (!serverlist) {
	       slog.
	       p(Logger::
		 Notice) <<
	       "CServer::CServer: serverlist is a null-pointer\n";}
	);
	if (!_OverviewFormat) {
		_OverviewFormat = new OverviewFmt;
	}
	if (!_ActiveDB) {
		// .active64 since 1.3.22 (64-bit article numbers), .active
		// before; an old .active is converted once.
		char old[MAXPATHLEN];
		snprintf(old, sizeof(old), "%s/.active", spooldir);
		snprintf(buf, sizeof(buf), "%s/.active64", spooldir);
		NVActiveDB::convert_v1(old, buf);
		_ActiveDB = _NVActiveDB = new NVActiveDB(buf);
	}

	ASSERT(if (!serverlist) {
	       slog.
	       p(Logger::
		 Notice) <<
	       "CServer::CServer: serverlist is a null-pointer\n";}
	);
	// other constructors
	LServer::init(spooldir);
	RServer::init(serverlist);

	ASSERT(if (!_ServerList) {
	       slog.
	       p(Logger::
		 Notice) <<
	       "CServer::CServer: serverlist is a null-pointer\n";
	       exit(9);}
	);
	_TTLActive = 300;
	_TTLDesc = 500;

	// One refresh of the active list at a time: a session that has a
	// list serves it while another one fetches (see CServer::active).
	snprintf(buf, sizeof(buf), "%s/.active.refresh", spooldir);
	_refresh_fd = open(buf, O_RDWR | O_CREAT | O_CLOEXEC, 0640);
	if (_refresh_fd < 0)
		slog.p(Logger::Warning) << "cannot open " << buf << ": "
		    << strerror(errno) << ", the active list refresh is not"
		    " serialized\n";
}

CServer::~CServer()
{
	VERB(slog.p(Logger::Debug) << "CServer::~CServer()\n");
	if (_refresh_fd >= 0)
		close(_refresh_fd);
	_refresh_fd = -1;
	if (_OverviewFormat) {
		delete _OverviewFormat;
		_OverviewFormat = NULL;
	}
	if (_NVActiveDB) {
		delete _NVActiveDB;
		_NVActiveDB = NULL;
		_ActiveDB = NULL;
	}
}

void CServer::filter_xref(Article *art, MPListEntry *server, const char *gname)
{
	// Xref is optional (RFC 3977/5536); nothing to filter without it
	if (!art->has_field("xref:"))
		return;

	std::string xref = art->getfield("xref:", 1);
	if (filter_xref_value(xref, server, gname)) {
		xref.append("\r\n");
		art->setfield("Xref:", xref.c_str());
	}
}

bool CServer::filter_xref_value(std::string & xref, MPListEntry *server,
				const char *gname)
{
	static const char delim[] = " \t\r\n";
	bool xref_changed = false;

	std::string::size_type beg_header =
		xref.find_first_not_of(delim, 5);
	std::string::size_type end_entry =
		xref.find_first_of(delim, beg_header);
	if (end_entry == std::string::npos)
		return false;

	// Keep the original text and separators of accepted entries. Building
	// once avoids moving the remaining suffix for every rejected entry.
	std::string filtered;
	filtered.reserve(xref.size());
	filtered.append(xref, 0, end_entry);
	while (end_entry != std::string::npos) {
		const std::string::size_type end_old = end_entry;
		const std::string::size_type beg_entry =
			xref.find_first_not_of(delim, end_old);

		if (beg_entry != std::string::npos) {
			const std::string::size_type colon =
				xref.find_first_of(": \t\r\n", beg_entry);
			if ((colon != std::string::npos) &&
			    (xref[colon] == ':')) {
				end_entry = xref.find_first_of(delim, colon);
				const std::string group =
					xref.substr(beg_entry,
						    colon - beg_entry);

				// Keep the selected group even if its server mapping
				// changed, as the original filter did.
				if ((gname == NULL || group != gname) &&
				    _ServerList->server(group.c_str()) != server)
					xref_changed = true;
				else
					filtered.append(xref, end_old,
					    end_entry == std::string::npos ? std::string::npos : end_entry - end_old);
			} else {
				// An unparseable entry ends filtering; preserve it and
				// everything after it exactly as before.
				filtered.append(xref, end_old, std::string::npos);
				end_entry = std::string::npos;
			}
		} else {
			// Preserve trailing whitespace after the final entry.
			filtered.append(xref, end_old, std::string::npos);
			end_entry = std::string::npos;
		}
	}

	if (xref_changed)
		xref.swap(filtered);
	return xref_changed;
}

/*
 * Drops the Xref entries of groups that other servers serve from the
 * overview records of a group (field is the Xref field's place in the
 * record, 0 being the article number), as filter_xref does for articles:
 * their numbers are another server's, and newsreaders use the Xref of the
 * overview to mark crossposts read.
 */
class XrefRecordFilter:public OverRecordFilter {
	CServer *_cs;
	MPListEntry *_server;
	const char *_gname;
	int _field;
  public:
	XrefRecordFilter(CServer * cs, MPListEntry * server,
			 const char *gname, int field)
	:_cs(cs), _server(server), _gname(gname), _field(field) {
	}
	virtual void filter(std::string & rec) const {
		std::string::size_type b = 0, e;
		for (int i = 0; i < _field; i++) {
			if ((b = rec.find('\t', b)) == std::string::npos)
				return;
			b++;
		}
		if ((e = rec.find('\t', b)) == std::string::npos)
			e = rec.length();
		std::string x = rec.substr(b, e - b);
		// the field keeps its name ("Xref:full"), or comes without
		bool named = strncasecmp(x.c_str(), "xref:", 5) == 0;
		if (!named)
			x.insert(0, "Xref: ");
		if (!_cs->filter_xref_value(x, _server, _gname))
			return;
		if (!named)
			x.erase(0, 6);
		rec.replace(b, e - b, x);
	}
};

bool CServer::refresh_lock(bool block)
{
	struct flock l;
	if (_refresh_fd < 0)
		return true;	// no lock file: fetch, as before
	memset(&l, 0, sizeof(l));
	l.l_type = F_WRLCK;
	l.l_whence = SEEK_SET;
	for (;;) {
		if (fcntl(_refresh_fd, block ? F_SETLKW : F_SETLK, &l) == 0) {
			_refresh_locked = true;
			return true;
		}
		if (errno == EINTR) {
			// after SIGTERM or SIGINT the process ends: it doesn't
			// wait for another process's fetch (that can take
			// ACTIVE_REPLY_SECONDS) and fetches nothing itself
			if (sockstream::stopping())
				return false;
			continue;
		}
		if (!block && (errno == EACCES || errno == EAGAIN))
			return false;	// another process is fetching
		slog.p(Logger::Warning) << "cannot lock the active list's refresh lock: "
		    << strerror(errno) << "\n";
		return true;	// fetch anyway rather than keep the old list
	}
}

void CServer::refresh_unlock()
{
	struct flock l;
	if (_refresh_fd < 0 || !_refresh_locked)
		return;
	_refresh_locked = false;
	memset(&l, 0, sizeof(l));
	l.l_type = F_UNLCK;
	l.l_whence = SEEK_SET;
	while (fcntl(_refresh_fd, F_SETLK, &l) != 0 && errno == EINTR)
		;
}

bool CServer::first_fill_failed_recently()
{
	uint64_t t;
	if (_refresh_fd < 0 ||
	    pread(_refresh_fd, &t, sizeof(t), 0) != (ssize_t) sizeof(t))
		return false;
	const uint64_t now = nvtime(NULL);
	// the retry mark's time: not longer than the list's own TTL
	const uint64_t retry = _TTLActive < ACTIVE_RETRY_SECONDS ?
	    _TTLActive : ACTIVE_RETRY_SECONDS;
	// (a time still to come: the clock was put back)
	return t <= now && now - t < retry;
}

void CServer::note_first_fill_failed()
{
	const uint64_t t = nvtime(NULL);
	if (_refresh_fd >= 0 &&
	    pwrite(_refresh_fd, &t, sizeof(t), 0) != (ssize_t) sizeof(t))
		slog.p(Logger::Warning) << "cannot write the active list's "
		    "refresh lock file: " << strerror(errno) << "\n";
}

ActiveDB *CServer::active(bool wait_for_refresh)
{
	_active_missing = false;
	// The validity is tested twice: another process may have refreshed the
	// list while this one waited for the refresh lock.
	if (active_valid())
		return _NVActiveDB;
	slog.p(Logger::Info) << "CServer::active: active database timed out\n";
	// The list is fetched without the database's lock - a slow news server
	// used to block every other session's GROUP for ACTIVE_REPLY_SECONDS -
	// and only one process fetches at a time: a session that has a list
	// serves that one while another refreshes, and waits only when there
	// is no list at all (first start, a damaged .active64) or when the
	// caller needs a fresh one (updatenews -a).
	// (refresh_lock is false when another process is fetching, or when
	// this one is stopping: then the list it has is served)
	unsigned long stamp;
	bool first_fill;
	{
		// A GROUP can add records before any full active-list refresh, so
		// the timestamp, not database emptiness, identifies a first fill.
		ActiveDBLock guard(_NVActiveDB);
		_NVActiveDB->getmtime(&stamp);
		first_fill = stamp <= ActiveDB::FIRST_REFRESH_PENDING;
	}
	if (!refresh_lock(wait_for_refresh || first_fill)) {
		// (a first fill waits for the lock: it failed only because
		// this process is stopping, and there is no list to give)
		_active_missing = first_fill;
		return _NVActiveDB;
	}
	// Another process may have refreshed the list between the check above
	// and the lock (the non-blocking branch included): its list is as fresh
	// as one this process would fetch, so nothing is fetched again. This is
	// the check that keeps the waiters from fetching the list a second time.
	// (It can throw, e.g. after SIGTERM: the refresh lock goes first.)
	bool valid;
	try {
		valid = active_valid();
	}
	catch(...) {
		refresh_unlock();
		throw;
	}
	if (valid) {
		refresh_unlock();
		return _NVActiveDB;
	}
	// Another session's first fill got no list a moment ago: the news
	// servers aren't asked again before the retry time
	// (ACTIVE_RETRY_SECONDS, or the TTL if shorter), as the retry mark
	// below does for a list that exists.
	if (first_fill && !wait_for_refresh && first_fill_failed_recently()) {
		refresh_unlock();
		_active_missing = true;
		return _NVActiveDB;
	}
	try {
		// Keep first-fill waiters waiting even after the first upstream
		// applies records. A stopped first fill leaves this marker for the
		// next attempt; an established list invalidated by -a has its own
		// timestamp. Check and set together against concurrent invalidation.
		{
			ActiveDBLock guard(_NVActiveDB, NVcontainer::ExclLock);
			_NVActiveDB->getmtime(&stamp);
			if (stamp == 0)
				_NVActiveDB->setmtime(ActiveDB::FIRST_REFRESH_PENDING, 1);
		}
		try {
			RServer::active();
		}
		catch(const CorruptDBError &) {
			// The old list was damaged, and a new, empty database
			// started: once more, as a first fill. (The empty one
			// was served as the list until the retry time.)
			first_fill = true;
			RServer::active();
		}
		if (first_fill && _active_incomplete && !_active_any_complete) {
			// No news server gave a list, and there is none
			// yet: LIST ACTIVE answers an error, not an empty
			// list as if the servers had no groups. The
			// first-fill mark stays (a retry mark made the empty
			// list look fresh to every session); the failure's
			// time in the lock file keeps the next tries from
			// asking again too soon.
			_active_missing = true;
			if (!sockstream::stopping())
				note_first_fill_failed();
		}
		// (not when the fetch failed because this process is
		// stopping: that says nothing about the news servers, and the
		// mark kept every other session from fetching the list for
		// ACTIVE_RETRY_SECONDS, serving an old or even empty one)
		else if (_active_incomplete && !sockstream::stopping()) {
			// Avoid fetching every server on every request when
			// one is down, without extending the normal TTL.
			nvtime_t now = nvtime(NULL);
			nvtime_t retry = _TTLActive < ACTIVE_RETRY_SECONDS ?
			    _TTLActive : ACTIVE_RETRY_SECONDS;
			nvtime_t age = _TTLActive - retry;
			_NVActiveDB->setmtime(now > age && now - age > ActiveDB::INVALIDATED ?
			    now - age : ActiveDB::INVALIDATED + 1, 1);
		}
	}
	catch(Error & e) {
		slog.p(Logger::Alert)
		    <<
		    "CServer::active: UNEXPECTED EXCEPTION CAUGHT, WHILE IN CRITICAL REGION!\n"
		    <<
		    "CServer::active: PLEASE REPORT THIS AT https://github.com/go-while/NewsCache/issues\n";
		e.print();
	}
	catch(...) {
		slog.p(Logger::Alert)
		    <<
		    "CServer::active: UNEXPECTED EXCEPTION CAUGHT, WHILE IN CRITICAL REGION!\n"
		    <<
		    "CServer::active: PLEASE REPORT THIS AT https://github.com/go-while/NewsCache/issues\n";
	}
	refresh_unlock();
	return _NVActiveDB;
}

GroupInfo *CServer::groupinfo(const char *name)
{
	VERB(slog.
	     p(Logger::Debug) << "CServer::groupinfo(" << name << ")\n");
	ASSERT(if (strlen(name) > 512) {
	       throw
	       AssertionError
	       ("CServer::groupinfo: Name of newsgroup too long\n",
		ERROR_LOCATION);}
	);

	static GroupInfo agroup;
	int errc;
	MPListEntry *mpe;

	if ((mpe = _ServerList->server(name)) == NULL) {
		throw NoSuchGroupError("no such group", ERROR_LOCATION);
	}
	if (mpe->flags & MPListEntry::F_OFFLINE)
		return LServer::groupinfo(name);

	// (a time still to come is stale too: the clock was put back)
	nvtime_t now = nvtime(NULL);
	if ((errc = _NVActiveDB->get(name, &agroup)) < 0 ||
	    agroup.mtime() > now ||
	    agroup.mtime() + mpe->groupTimeout < now) {
		VERB(slog.p(Logger::Debug) << "CServer::groupinfo " 
				<< "groupinfo timed out\n");
		// If the news server fails, use the cached values. Without
		// them the error goes on as it is: it isn't a NoSuchGroupError,
		// which the client would get as "411 no such group" (the
		// server's 411 is one already, from RServer::selectgroup).
		try {
			RServer::selectgroup(name, 1);
			agroup = _CurrentGroup;
		}
		catch(ResponseError & re) {
			if (errc < 0)
				throw;
		}
		catch(SystemError & sr) {
			if (errc < 0)
				throw;
		}
	}
	return &agroup;
}

Newsgroup *CServer::getgroup(const char *name)
{
	VERB(slog.
	     p(Logger::Debug) << "CServer::getgroup(" << name << ")\n");
	// A corrupt database is moved aside and a new one started (see
	// NVcontainer::corrupt): then once more, on the new one.
	try {
		return getgroup_once(name);
	}
	catch(const CorruptDBError & e) {
		return getgroup_once(name);
	}
}

Newsgroup *CServer::getgroup_once(const char *name)
{
	CNewsgroup *grp;
	MPListEntry *mpe;

	if ((mpe = _ServerList->server(name)) == NULL) {
		throw NoSuchGroupError("no such group", ERROR_LOCATION);
	}

	if (mpe->flags & MPListEntry::F_OFFLINE) {
		// offline => use NVNewsgroup
		GroupInfo grpinfo;
		if (_NVActiveDB->get(name, &grpinfo) < 0)
			throw NoSuchGroupError("no such group",
					       ERROR_LOCATION);
		NVNewsgroup *grp =
		    new NVNewsgroup(_OverviewFormat, _SpoolDirectory,
				    name);
		try {
			grp->setsize(grpinfo.first(), grpinfo.last());
		}
		catch(...) {
			delete grp;
			throw;
		}
		return grp;
	}

	if (!(mpe->flags & MPListEntry::F_CACHED)) {
		// not-cached => use RNewsgroup
		GroupInfo *grpinfo = groupinfo(name);
		if (_NVActiveDB->get(name, grpinfo) < 0)
			throw NoSuchGroupError("no such group",
					       ERROR_LOCATION);
		RNewsgroup *grp =
		    new RNewsgroup(this, _OverviewFormat, name);
		grp->setsize(grpinfo->first(), grpinfo->last());
		grp->setttl(mpe->groupTimeout);
		return grp;
	}

	GroupInfo *grpinfo = groupinfo(name);
	grp = new CNewsgroup(this, _OverviewFormat, _SpoolDirectory, name);
	try {
		grp->setsize(grpinfo->first(), grpinfo->last());
	}
	catch(...) {
		delete grp;
		throw;
	}
	grp->setttl(mpe->groupTimeout);
	grp->setretrystamps(_retry_stamps);
	return grp;
}

int CServer::post(Article * article)
{
	VERB(slog.p(Logger::Debug) << "CServer::post(Article*)\n");
	int r;

	if ((r = RServer::post(article)) < 0) {
		spoolarticle(article);
		return 1;
	}
#ifdef ENABLE_HEADERLOG
	char fn[MAXPATHLEN];
	fstream fs;
	struct timeval tv;

	gettimeofday(&tv, NULL);

	if (snprintf(fn, sizeof(fn), "%s/.headerlog", _SpoolDirectory) >=
	    (int) sizeof(fn)) {
		// can't happen: SpoolDirectory is at most MAXSPOOLDIRLEN
		// (Config::read, LServer::init), far below MAXPATHLEN; the
		// check is for GCC (-Wformat-truncation), which can't see that
		slog.p(Logger::Error) << "SpoolDirectory too long for "
		    << ".headerlog, article header not logged\n";
		return 0;
	}
	fs.open(fn, ios::app);
	if (!fs.is_open()) {
		slog.p(Logger::Error) << "cannot open " << fn
		    << " for header logging; article header not logged\n";
		return 0;
	}
	fs << getpid() << " " << tv.tv_sec << endl;
	// The header as the client sent it, but without control bytes
	// other than the line ends and tabs (ESC sequences would act on
	// the terminal of whoever reads the file).
	ostringstream head;
	article->write(head, Article::Head);
	string h = head.str();
	for (string::size_type i = 0; i < h.size(); i++) {
		unsigned char c = (unsigned char) h[i];
		if ((c < 0x20 && c != '\t' && c != '\r' && c != '\n') ||
		    c == 0x7f)
			h[i] = '?';
	}
	fs << h;
	fs.close();
#endif
	return 0;
}

void CServer::spoolarticle(Article * article)
{
	VERB(slog.p(Logger::Debug) << "CServer::spoolarticle\n");

	try {
		pSpool->spoolArt(*article);
	} catch(const SystemError &) {
		slog.p(Logger::Error) << "CServer::spoolarticle: catched\
		SystemError while spooling article\n";
		throw;
	}
	catch(...) {
		slog.p(Logger::Error) << "CServer::spoolarticle: catched\
		unknown error while spooling article\n";
		throw;
	}
}

// The Message-ID for the log. A spooled article may have none (servers
// with dontgenmsgid): getfield threw NoSuchFieldError, and postspooled
// lost the article, whose spool file getSpooledArt had removed already.
static string logged_msgid(Article * a)
{
	return a->has_field("message-id:") ? a->getfield("message-id:") :
	    string("(none)");
}

void CServer::postspooled(void)
{
	VERB(slog.p(Logger::Debug) << "CServer::postspooled()\n");

	Article *pA;
	string name;
	int s;
	// Articles whose news server wasn't reached in this run: they stay,
	// and the others are still posted. (The run used to end at the
	// first: one news server down kept back the articles for all the
	// others, as readdir returned that article first every time.)
	set < string > kept;

	// An article stays in .artSpool until it is posted or moved to
	// .badArticles, so only one process may post at a time.
	if (!pSpool->lockPosting()) {
		slog.p(Logger::Notice) << "another process posts the spooled"
		    " articles\n";
		return;
	}
	try {
		for (pA = pSpool->nextSpooledArt(name, &kept); pA != NULL;
		     pA = pSpool->nextSpooledArt(name, &kept)) {
			try {
				s = RServer::post(pA);
				if (s == -1) {
					// A news server of the article not
					// reached (or offline): it stays for
					// the next run (such articles used to
					// go to .badArticles, which nothing
					// posts)
					kept.insert(name);
					delete pA;
					continue;
				} else if (s == -2) {
					slog.p(Logger::Error)
					    << "CServer::postspooled():\
					RServer::post returns -2; ID:" << logged_msgid(pA) << "\n";
					pSpool->storeBadArt(*pA);
				}
			}
			catch(const InvalidArticleError & e) {
				// Parsing the rejected article for a Message-ID can
				// throw again before it reaches .badArticles.
				slog.p(Logger::Error) << "invalid spooled article "
				    << name << ": " << e._errtext << "\n";
				// (an exception from this handler isn't
				// caught by the catch(...) below)
				try {
					pSpool->storeBadArt(*pA);
				}
				catch(...) {
					delete pA;
					throw;
				}
			}
			catch(...) {
				// the article stays in the spool
				delete pA;
				throw;
			}
			delete pA;
			pSpool->removeSpooledArt(name);
		}
		if (!kept.empty())
			slog.p(Logger::Notice) << "news server not reached, "
			    << kept.size() << " spooled articles kept for the"
			    " next run\n";
	}
	catch(const SystemError &) {
		slog.p(Logger::Error) << "CServer::postspooled():\
			Error posting articles from spool\n";
		pSpool->unlockPosting();
		throw;
	}
	catch(...) {
		slog.p(Logger::Error) << "CServer::postspooled();\
			Unknown error while posting articles\n";
		pSpool->unlockPosting();
		throw;
	}
	pSpool->unlockPosting();
}

void CServer::listgroup(const char *gname, char *lstgrp,
			artnum_t f, artnum_t l)
{
	VERB(slog.
	     p(Logger::
	       Debug) << "CServer::listgroup(" << gname << ",...)\n");
	ASSERT(if (!gname) {
	       throw
	       AssertionError
	       ("CServer::listgroup: gname parameter is a null-pointer",
		ERROR_LOCATION);}
	       if (!lstgrp) {
	       throw
	       AssertionError
	       ("CServer::listgroup: lstgrp parameter is a null-pointer",
		ERROR_LOCATION);}
	);
	MPListEntry *mpe;

	mpe = _ServerList->server(gname);
	if (mpe->flags & MPListEntry::F_OFFLINE)
		throw NSError("cannot listgroup in offline mode",
			      ERROR_LOCATION);

	RServer::listgroup(gname, lstgrp, f, l);
}

void CServer::overviewdb(Newsgroup * ng, artnum_t fst,
			 artnum_t lst, ReplyBudget * chunk)
{
	VERB(slog.p(Logger::Debug) << "CServer::overviewdb(*ng,"
	     << fst << "-" << lst << ")\n");
	MPListEntry *mpe;

	mpe = _ServerList->server(ng->name());
	if (mpe->flags & MPListEntry::F_OFFLINE)
		return;

	// the Xref field's place in our records (0 = none)
	OverviewFmt *of = ng->getoverviewfmt();
	int field = 0;
	for (int i = 0; of && i < of->nfields(); i++) {
		if (strcasecmp(of->fieldname(i), "xref:") == 0) {
			field = i + 1;
			break;
		}
	}
	if (!field) {
		RServer::overviewdb(ng, fst, lst, chunk);
		return;
	}
	XrefRecordFilter xf(this, mpe, ng->name(), field);
	ng->setrecordfilter(&xf);
	try {
		RServer::overviewdb(ng, fst, lst, chunk);
	}
	catch(...) {
		ng->setrecordfilter(NULL);
		throw;
	}
	ng->setrecordfilter(NULL);
}

/* CServer::article
 * Description:
 *   Return a given article of a given newsgroup
 * Parameters:
 *   gname ... Name of the newsgroup
 *   nbr ... Number of the article
 * Return:
 *   Pointer to a statically preallocated article
 * Exceptions:
 *   SystemError ... if the connection to the news server fails
 *   NoNewsServerError ... if no news server is configured for this group
 *   NoSuchGroupError ... if the group does not exist
 *   NoSuchArticleError ... if the requested article does not exist, or
 *     in offline mode
 */
void CServer::article(const char *gname, artnum_t nbr, Article * art)
{
	VERB(slog.p(Logger::Debug) << "CServer::article(" << nbr << ")\n");
	MPListEntry *mpe;

	mpe = _ServerList->server(gname);
	// (not available, as for an article by message-ID: 423, no error)
	if (mpe->flags & MPListEntry::F_OFFLINE)
		throw NoSuchArticleError("cannot retrieve articles in offline mode",
					 ERROR_LOCATION);

	RServer::article(gname, nbr, art);
	filter_xref(art, mpe, gname);
}

// Match the opaque NNTP identifier in "220 number <id> [text]". A
// server can assign it independently of the article's Message-ID header.
static bool article_reply_matches(const string &resp, const char *id)
{
	const char *p = resp.c_str() + 3;
	artnum_t number;
	if ((*p != ' ' && *p != '\t') || !next_artnum(&p, &number) ||
	    (*p != ' ' && *p != '\t'))
		return false;
	string::size_type b = resp.find_first_not_of(" \t", p - resp.c_str());
	if (b == string::npos)
		return false;
	return resp.compare(b, resp.find_first_of(" \t", b) - b, id) == 0;
}

// Only 430 is a definite miss. Any other failure is remembered until
// the remaining providers have had a chance to return the article.
bool CServer::ask_article(const char *id, Article *art, bool &failed)
{
	try {
		connect();
		const string cmd = string("article ") + id + "\r\n";
		const string resp = issue(cmd.c_str(), NULL);
		if (resp == "430" || resp.compare(0, 4, "430 ") == 0 ||
		    resp.compare(0, 4, "430\t") == 0)
			return false;
		if (NNTP_ISCODE(resp.c_str(), "220") && article_reply_matches(resp, id)) {
			readarticle(art);
			art->setnbr(0);
			return true;
		}
		slog.p(Logger::Warning) << "news server " << _CurrentServer->hostname
		    << ": unexpected reply to ARTICLE " << id << ": " << resp << "\n";
		// A wrong 220 has an unread body, as may other unexpected
		// positive replies. Close it before the next command.
		reply_unexpected(resp);
	}
	catch(const SystemError &e) {
		slog.p(Logger::Warning) << _CurrentServer->hostname
		    << ": ARTICLE " << id << " failed: " << e._errtext << "\n";
	}
	catch(const ResponseError &e) {
		slog.p(Logger::Warning) << _CurrentServer->hostname
		    << ": ARTICLE " << id << " failed: " << e._got << "\n";
	}
	failed = true;
	return false;
}

void CServer::article(const char *id, Article * art)
{
	VERB(slog.p(Logger::Debug) << "CServer::article(" << id << ")\n");
	bool failed = false;
	MPListEntry *cs = _CurrentServer;
	if (cs && !(cs->flags & MPListEntry::F_OFFLINE) && ask_article(id, art, failed)) {
		const char *gname = _CurrentGroup.name()[0] ? _CurrentGroup.name() : NULL;
		filter_xref(art, cs, gname);
		return;
	}
	for (unsigned int i = 0; i < _ServerList->entries.size(); i++) {
		MPListEntry *server = &_ServerList->entries[i];
		if (server == cs || !server->hostname[0] ||
		    (server->flags & MPListEntry::F_OFFLINE))
			continue;
		setserver(server);
		if (ask_article(id, art, failed)) {
			filter_xref(art, server);
			return;
		}
	}
	if (failed)
		throw SystemError("article lookup failed on a news server", -1, ERROR_LOCATION);
	throw NoSuchArticleError(id, ERROR_LOCATION);
}

/*
 * Local Variables:
 * mode: c++
 * tab-width: 4
 * c-basic-offset: 4
 * End:
 */

#ifndef _NSError_h_
#define _NSError_h_

#include <stdlib.h>
#include <errno.h>

#include <string>

#include "Debug.h"
#include "Logger.h"
#include "Error.h"

/*
 * 2002-10-17 Herbert Straub: reformatting the print method output (one line)
 * 2002-10-22 Herbert Straub: changing NSError::print() to print(), because it
 * 	produces a wrong Type Information in the logfile.
 * 2002-10-29 Herbert Straub: moving VERB in contructor to class Error
 */

/* NSError: ErrorCodes 
 */

/**
 * \class NSError
 * \author Thomas Gschwind
 *
 * \bug Documentation is missing.
 */
class NSError:public Error {
  public:
	NSError(const char *txt = "unknown"):Error(txt) {
	}
	NSError(const char *txt, const char *file, const char *function,
			int line)
		: Error(txt, file, function, line) {
	}
	NSError(const std::string & txt):Error(txt) {
	}
	NSError(const std::string & txt, const char *file, const char *function,
			int line)
		: Error(txt, file, function, line) {
	}
	virtual ~ NSError() {
	}

	virtual void print() const {
		slog << "Exception! "
		    << " Type: NServer"
		    << " File: " << _file
		    << " Function: " << _function
		    << " Line: " << _line << " Desc: " << _errtext << "\n";
	}
};

/**
 * \class NoSuchFieldError
 * \author Thomas Gschwind
 *
 * \bug Documentation is missing.
 */
class NoSuchFieldError:public NSError {
  public:
	NoSuchFieldError(const char *txt):NSError(txt)
	{ }

	NoSuchFieldError(const char *txt, const char *file,
					 const char *function, int line)
		: NSError(txt, file, function, line)
	{ }

	NoSuchFieldError(const std::string & txt)
		: NSError(txt)
	{ }

	NoSuchFieldError(const std::string & txt, const char *file,
					 const char *function, int line)
		: NSError(txt, file, function, line)
	{ }

	virtual void print() const {
		slog << "Exception!"
		    << " Type: NotFound"
		    << " File: " << _file
		    << " Function: " << _function
		    << " Line: " << _line << " Desc: " << _errtext << "\n";
	}
};

/**
 * \class NoNewsServerError
 * \author Thomas Gschwind
 *
 * \bug Documentation is missing.
 */
class NoNewsServerError:public NSError {
  public:
	NoNewsServerError(const char *txt = "unknown")
		: NSError(txt)
	{ }

	NoNewsServerError(const char *txt, const char *file,
					  const char *function, int line)
		: NSError(txt, file, function, line)
	{ }

	NoNewsServerError(const std::string & txt)
		: NSError(txt)
	{ }

	NoNewsServerError(const std::string & txt, const char *file,
					  const char *function, int line)
		: NSError(txt, file, function, line)
	{ }

	virtual void print() const {
		slog << "Exception!"
		    << " Type: NoNewsServer"
		    << " File: " << _file
		    << " Function: " << _function
		    << " Line: " << _line << " Desc: " << _errtext << "\n";
	}
};

/**
 * \class NoSuchGroupError
 * \author Thomas Gschwind
 *
 * \bug Documentation is missing.
 */
class NoSuchGroupError:public NSError {
  public:
	NoSuchGroupError(const char *txt = "unknown")
		: NSError(txt) { }
	
	NoSuchGroupError(const char *txt, const char *file,
					 const char *function, int line)
		: NSError(txt, file, function, line)
	{ }

	NoSuchGroupError(const std::string & txt)
		: NSError(txt)
	{ }
	NoSuchGroupError(const std::string & txt, const char *file,
					 const char *function, int line)
		: NSError(txt, file, function, line)
	{ }

	virtual void print() const {
		slog << "Exception!"
		    << " Type: NoSuchGroup"
		    << " File: " << _file
		    << " Function: " << _function
		    << " Line: " << _line << " Desc: " << _errtext << "\n";
	}
};

/**
 * \class DuplicateArticleError
 * \author Thomas Gschwind
 *
 * \bug Documentation is missing.
 */
class DuplicateArticleError:public NSError {
  public:
	DuplicateArticleError(const char *txt = "unknown")
		: NSError(txt)
	{ }

	DuplicateArticleError(const char *txt, const char *file,
						  const char *function,
						  int line)
		: NSError(txt, file, function, line)
	{ }

	DuplicateArticleError(const std::string & txt)
		: NSError(txt)
	{ }

	DuplicateArticleError(const std::string & txt, const char *file,
						  const char *function, int line)
		: NSError(txt, file, function, line)
	{ }

	virtual void print() const {
		slog << "Exception!"
		    << " Type: DuplicateArticle"
		    << " File: " << _file
		    << " Function: " << _function
		    << " Line: " << _line << " Desc: " << _errtext << "\n";
	}
};

/**
 * \class ArticleTooLargeError
 * An article larger than MaxArticleSize: a SystemError to everyone but
 * the prefetch, which goes on with the next article.
 */
class ArticleTooLargeError:public SystemError {
  public:
	ArticleTooLargeError(const char *file, const char *function, int line)
		: SystemError("article larger than MaxArticleSize", -1,
			      file, function, line)
	{ }
};

/**
 * \class NoSuchArticleError
 * \author Thomas Gschwind
 *
 * \bug Documentation is missing.
 */
class NoSuchArticleError:public NSError {
  public:
	NoSuchArticleError(const char *txt = "unknown")
		: NSError(txt)
	{ }

	NoSuchArticleError(const char *txt, const char *file,
					   const char *function, int line)
		: NSError(txt, file, function, line)
	{ }

	 NoSuchArticleError(const std::string & txt)
		 : NSError(txt)
	 { }
	NoSuchArticleError(const std::string & txt, const char *file,
			   const char *function, int line):NSError(txt,
								   file,
								   function,
								   line) {
	}

	virtual void print() const {
		slog << "Exception!"
		    << " Type: NoSuchArticle"
		    << " File: " << _file
		    << " Function: " << _function
		    << " Line: " << _line << " Desc: " << _errtext << "\n";
	}
};

/**
 * \class PostingFailedError
 * \author Thomas Gschwind
 *
 * \bug Documentation is missing.
 */
class PostingFailedError:public NSError {
  public:
	PostingFailedError(const char *txt = "unknown")
		: NSError(txt)
	{ }

	PostingFailedError(const char *txt, const char *file,
					   const char *function, int line)
		: NSError(txt, file, function, line)
	{ }

	PostingFailedError(const std::string & txt)
		: NSError(txt)
	{ }

	PostingFailedError(const std::string & txt, const char *file,
					   const char *function, int line)
		: NSError(txt, file, function, line)
	{ }

	virtual void print() const {
		slog << "Exception!"
		    << " Type: PostingFailedError"
		    << " File: " << _file
		    << " Function: " << _function
		    << " Line: " << _line << " Desc: " << _errtext << "\n";
	}
};

class NotAllowedError:public NSError {
  public:
	NotAllowedError(const char *txt = "unknown"):NSError(txt) {
	}

	NotAllowedError(const char *txt, const char *file,
					const char *function, int line)
		: NSError(txt, file, function, line)
	{ }

	NotAllowedError(const std::string & txt)
		: NSError(txt)
	{ }

	NotAllowedError(const std::string & txt, const char *file,
					const char *function, int line)
		: NSError(txt, file, function, line)
	{ }

	virtual void print() const {
		slog << "Exception!"
		    << " Type: NoSuchArticle"
		    << " File: " << _file
		    << " Function: " << _function
		    << " Line: " << _line << " Desc: " << _errtext << "\n";
	}
};

/**
 * \class UsageError
 * \author Thomas Gschwind
 *
 * \bug Documentation is missing.
 */
class UsageError:public NSError {
  public:
	UsageError(const char *txt = "unknown"):NSError(txt)
	{ }

	UsageError(const char *txt, const char *file,
			   const char *function, int line)
		: NSError(txt, file, function, line)
	{ }

	UsageError(const std::string & txt)
		: NSError(txt)
	{ }

	UsageError(const std::string & txt, const char *file,
			   const char *function, int line)
		: NSError(txt, file, function, line)
	{ }

	virtual void print() const {
		slog << "Exception!"
		    << " Type: Usage"
		    << " File: " << _file
		    << " Function: " << _function
		    << " Line: " << _line << " Desc: " << _errtext << "\n";
	}
};
typedef UsageError UsageErr;

/**
 * \class ResponseError
 * \author Thomas Gschwind
 *
 * \bug Documentation is missing.
 */
class ResponseError:public NSError {
  public:
	std::string _command;
	std::string _expected;
	std::string _got;

	ResponseError()
	{ }

	ResponseError(const char *command, const char *exp,
				  const char *got)
		: _command(command), _expected(exp), _got(got)
	{
		slog.p(Logger::Error);
		ResponseError::print();
	}

	ResponseError(const char *command, const char *exp,
				  const std::string & got)
		: _command(command), _expected(exp), _got(got)
	{
		slog.p(Logger::Error);
		ResponseError::print();
	}

	ResponseError(const std::string & command, const std::string & exp,
				  const std::string & got)
		: _command(command), _expected(exp), _got(got)
	{
		slog.p(Logger::Error);
		ResponseError::print();
	}

	virtual void print() const {
		slog << "Exception!"
		    << " Type: Response"
		    << " File: " << _file
		    << " Function: " << _function
		    << " Line: " << _line
		    << " Cmd : " << _command
		    << " Exp : " << _expected << " Got : " << _got << "\n";
	}
};
typedef ResponseError ResponseErr;

// A range reply could not be completed from the upstream. The command loop
// must not turn a partially written multi-line reply into a successful one.
class UpstreamReplyError:public Error {
  public:
	explicit UpstreamReplyError(const std::string & text):Error(text) { }
};

// Whether a reply that isn't the one a command expects says that the
// server doesn't support the command: 500, 501 or 503 (RFC 3977 3.2.1; a
// 503 with the end of the connection behind it was taken for a close by
// RServer::issue, which sent the command again), or a positive reply the
// command doesn't expect: the command can't be framed with that server
// (RServer::reply_unexpected closed the connection). So does a 400 that
// RServer::issue returns (to OVER or LISTGROUP, on a new connection too or
// with no retry left).
// Other replies, such as 403, 480 or 502, are failures of the request, not
// of the command.
inline bool reply_unsupported(const std::string & got)
{
	return got.compare(0, 3, "400") == 0 ||
	    got.compare(0, 3, "500") == 0 || got.compare(0, 3, "501") == 0 ||
	    got.compare(0, 3, "503") == 0 ||
	    (!got.empty() && got[0] >= '1' && got[0] <= '3');
}

// Only an unsupported LISTGROUP (or its range form) permits an overview
// fallback. Other replies, such as 403 or 502, are upstream failures. A
// positive reply other than 211 counts as unsupported: LISTGROUP can't be
// framed with that server (RServer::reply_unexpected closed the
// connection). Only LISTGROUP's own reply counts: a refused GROUP, or a
// failed login or set-up on the way, stays an upstream failure.
inline bool listgroup_unsupported(const ResponseError & e)
{
	if (e._command.compare(0, 9, "listgroup") != 0)
		return false;
	return e._got == "not supported" || reply_unsupported(e._got);
}

#endif

/*
 * Local Variables:
 * mode: c++
 * tab-width: 4
 * c-basic-offset: 4
 * End:
 */

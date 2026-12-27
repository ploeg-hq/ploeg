"""Starts Hermes Agent's ACP server inside its own process.

`hermes acp` only shows a session: it starts a gateway daemon that runs the
agent and outlives the command. Handing the server a session manager makes it
run the agent itself, so the Run ends when its process does.
docs/contracts/acp-profiles.md, section `hermes`.
"""

import asyncio


def main() -> None:
    from acp_adapter import entry
    from agent.ssl_verify import install_truststore

    entry._setup_logging()
    entry._load_env()
    install_truststore()

    import acp
    from acp_adapter.server import HermesACPAgent
    from acp_adapter.session import SessionManager

    asyncio.run(acp.run_agent(HermesACPAgent(SessionManager()), use_unstable_protocol=True))


if __name__ == "__main__":
    main()

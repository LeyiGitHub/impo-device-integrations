"""One shared task channel on an adapter's existing, independently paired link."""
import asyncio

from .chat import ChatChannel, ChatError
from .delegation import ImpoDelegateRunner
from .turns import TurnReducer


class TaskChannelWorker:
    def __init__(self, session, manager, *, account_ref, node_id, session_id,
                 state_path, source_kind, on_ready=None):
        self.session, self.manager = session, manager
        self.scope = dict(account_ref=account_ref, node_id=node_id,
                          session_id=session_id, state_path=state_path)
        self.source_kind, self.on_ready = source_kind, on_ready
        self.channel = None

    async def run(self, stop):
        reducer = TurnReducer(**self.scope)
        if reducer.status in {"awaiting_ack", "accepted"}:
            reducer.close(reducer.state["active"]["request_id"], reason="cancelled")
        self.channel = ChatChannel(self.session, reducer)
        await self.channel.start()
        self.manager.runner = ImpoDelegateRunner(self.channel, source_kind=self.source_kind)
        if self.on_ready:
            self.on_ready(True)
        waiter = asyncio.create_task(stop.wait())
        try:
            await asyncio.wait({waiter, self.channel.subscription.done}, return_when=asyncio.FIRST_COMPLETED)
            if not stop.is_set():
                raise ChatError("Task reply subscription ended")
        finally:
            waiter.cancel()
            await asyncio.gather(waiter, return_exceptions=True)

    async def close(self):
        self.manager.runner = None
        await self.manager.close()
        if self.channel:
            await self.channel.close()
        if self.on_ready:
            self.on_ready(False)

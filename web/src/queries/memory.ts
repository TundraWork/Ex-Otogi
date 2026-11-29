import { queryOptions } from "@tanstack/react-query";
import { api, data } from "@/api/client";

/** memoryQuery is every agent's memory of chat, a book per agent and bot
 * account, those not in use too. */
export const memoryQuery = (chat: string) =>
  queryOptions({
    queryKey: ["modules", "chat", "memory", chat],
    queryFn: () => data(api.GET("/api/modules/chat/memory/{chat}", { params: { path: { chat } } })),
  });

/** addMemory adds the operator's entry to agent's book of chat; people maps
 * actor IDs to names, and none makes it about the chat itself. */
export const addMemory = (chat: string, agent: string, text: string, people: Record<string, string>) =>
  data(
    api.POST("/api/modules/chat/memory/{chat}/{agent}", {
      params: { path: { chat, agent } },
      body: Object.keys(people).length > 0 ? { text, people } : { text },
    }),
  );

/** editMemory sets an entry's text and, for the operator's, who it is
 * about when people is given. */
export const editMemory = (chat: string, agent: string, id: number, text: string, people?: Record<string, string>) =>
  data(
    api.PATCH("/api/modules/chat/memory/{chat}/{agent}/{id}", {
      params: { path: { chat, agent, id } },
      body: people ? { text, people } : { text },
    }),
  );

export const removeMemory = (chat: string, agent: string, id: number) =>
  data(api.DELETE("/api/modules/chat/memory/{chat}/{agent}/{id}", { params: { path: { chat, agent, id } } }));

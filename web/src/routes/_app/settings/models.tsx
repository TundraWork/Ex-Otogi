import { createFileRoute } from "@tanstack/react-router";
import { ProviderModels } from "@/components/settings/llm-models";
import { settingsSearch } from "@/components/settings/settings-card";
import { SectionPage } from "@/components/settings/settings-page";
import { modelsPage } from "@/lib/settings";
import { settingsQuery } from "@/queries/modules";
import { providersQuery } from "@/queries/system";

export const Route = createFileRoute("/_app/settings/models")({
  validateSearch: settingsSearch,
  loader: ({ context }) => {
    void context.queryClient.prefetchQuery(settingsQuery({ section: modelsPage.section }));
    void context.queryClient.prefetchQuery(providersQuery);
  },
  head: () => ({ meta: [{ title: "Models · otogi" }] }),
  component: () => (
    <SectionPage
      page={modelsPage}
      about="The providers modules reach models through: language models for agents and media, decision models for Decisions. Each is under the name modules use for it. Saving rebuilds the providers and restarts the running modules that use one. If one of those modules cannot be rebuilt, nothing is saved."
    >
      <ProviderModels />
    </SectionPage>
  ),
});

import { useTranslation } from "react-i18next";

import { CopyButton } from "~/components/CopyButton";
import { Card, CardContent, CardHeader, CardTitle } from "~/components/ui/card";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "~/components/ui/tabs";

const EXAMPLES = {
  typescript: `import { createClient } from "@opengent/sdk";

const client = createClient({
  baseUrl: process.env.OPENGENT_BASE_URL,
  apiKey: process.env.OPENGENT_API_KEY,
  tenant: process.env.OPENGENT_TENANT,
});
const projects = await client.projects.list();
console.log(projects.items);`,
  python: `from opengent import Client

# Reads OPENGENT_BASE_URL, OPENGENT_API_KEY and OPENGENT_TENANT
with Client() as client:
    projects = client.projects.list()
    print(projects.items)`,
  go: `package main

import (
    "context"
    "fmt"

    opengent "github.com/opengent7/opengent/sdk/go"
    "github.com/opengent7/opengent/sdk/go/gen"
)

func main() {
    // Reads OPENGENT_BASE_URL, OPENGENT_API_KEY and OPENGENT_TENANT
    client, err := opengent.New(opengent.Options{})
    if err != nil { panic(err) }
    projects, err := client.Projects.List(context.Background(), &gen.ListProjectsParams{})
    if err != nil { panic(err) }
    fmt.Println(projects.Items)
}`,
};

export function SDKExamples() {
  const { t } = useTranslation("serviceAccounts");
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("examples.title")}</CardTitle>
      </CardHeader>
      <CardContent>
        <Tabs defaultValue="typescript">
          <TabsList variant="line">
            {(Object.keys(EXAMPLES) as (keyof typeof EXAMPLES)[]).map((language) => (
              <TabsTrigger key={language} value={language}>
                {t(`examples.${language}`)}
              </TabsTrigger>
            ))}
          </TabsList>
          {(Object.entries(EXAMPLES) as [keyof typeof EXAMPLES, string][]).map(
            ([language, code]) => (
              <TabsContent key={language} value={language} className="pt-4">
                <div className="relative">
                  <div className="absolute top-2 right-2">
                    <CopyButton value={code} label={t(`examples.${language}`)} />
                  </div>
                  <pre className="overflow-x-auto rounded-lg bg-muted p-4 pr-11 text-xs">
                    <code>{code}</code>
                  </pre>
                </div>
              </TabsContent>
            ),
          )}
        </Tabs>
      </CardContent>
    </Card>
  );
}

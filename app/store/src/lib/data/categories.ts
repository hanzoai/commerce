import { sdk } from "@lib/config"
import { HttpTypes } from "@hanzo/commerce-types"

export const listCategories = async (query?: Record<string, any>) => {
  const limit = query?.limit || 100

  return sdk.client
    .fetch<{ product_categories: HttpTypes.StoreProductCategory[] }>(
      "/store/product-categories",
      {
        query: {
          fields:
            "*category_children, *products, *parent_category, *parent_category.parent_category",
          limit,
          ...query,
        },
      }
    )
    .then(({ product_categories }) => product_categories ?? [])
    .catch(() => [] as HttpTypes.StoreProductCategory[])
}

export const fetchCategoryByHandle = async (categoryHandle: string[]) => {
  const handle = `${categoryHandle.join("/")}`

  return sdk.client
    .fetch<HttpTypes.StoreProductCategoryListResponse>(
      `/store/product-categories`,
      {
        query: {
          fields: "*category_children, *products",
          handle,
        },
      }
    )
    .then(({ product_categories }) => product_categories?.[0])
}

export const getCategoryByHandle = async (categoryHandle: string[]) => {
  return fetchCategoryByHandle(categoryHandle).catch(() => undefined)
}
